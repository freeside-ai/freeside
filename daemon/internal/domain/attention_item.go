package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

func ProductionPublicationInvocationID(runID RunID) InvocationID {
	return InvocationID("publish-production-" + string(runID))
}

func ProductionReadyItemID(runID RunID) ItemID {
	return ItemID("production-ready-" + string(runID))
}

func ProductionBlockedItemID(runID RunID) ItemID {
	return ItemID("production-publish-blocked-" + string(runID))
}

func ProductionFindingAdjudicationItemID(runID RunID, round, revision int) ItemID {
	if revision == 1 {
		return ItemID(fmt.Sprintf("production-review-%s-%d", runID, round))
	}
	return ItemID(fmt.Sprintf("production-review-%s-%d-revision-%d", runID, round, revision))
}

type Subject struct {
	Type   SubjectType `json:"subject_type"`
	ID     SubjectID   `json:"subject_id"`
	RunID  *RunID      `json:"run_id"`
	TaskID *TaskID     `json:"task_id"`
}

func (s Subject) Validate() error {
	if !s.Type.valid() {
		return fmt.Errorf("subject type %q: %w", s.Type, ErrInvalidSubjectType)
	}
	if s.ID == "" {
		return fmt.Errorf("subject id: %w", ErrEmptyID)
	}
	if s.TaskID != nil && *s.TaskID == "" {
		return fmt.Errorf("subject task_id: %w", ErrEmptyID)
	}
	switch s.Type {
	case SubjectRun, SubjectProposalBatch:
		if s.RunID != nil && *s.RunID == "" {
			return fmt.Errorf("subject run_id: %w", ErrEmptyID)
		}
	case SubjectTask:
		if s.RunID != nil || s.TaskID == nil || SubjectID(*s.TaskID) != s.ID {
			return fmt.Errorf("task subject: %w", ErrParentKeyMismatch)
		}
	case SubjectProject, SubjectSystem:
		if s.TaskID != nil {
			return fmt.Errorf("unscoped subject task_id: %w", ErrParentKeyMismatch)
		}
		if s.RunID != nil {
			return fmt.Errorf("subject type %q with a run_id: %w", s.Type, ErrSubjectRunIDMismatch)
		}
	}
	return nil
}

type AgentClaim struct {
	Label      string           `json:"label"`
	Artifact   ArtifactID       `json:"artifact_id"`
	Digest     Digest           `json:"digest"`
	Provenance Provenance       `json:"provenance"`
	Text       *ClaimText       `json:"text"`
	Metadata   EvidenceMetadata `json:"metadata"`
}

const MaxClaimTextBytes = 1 << 16

const AgentQuestionClaimLabel = "Question"

type ClaimText struct {
	MediaType ClaimMediaType `json:"media_type"`
	Content   string         `json:"content"`
}

func (t ClaimText) ComputeDigest() Digest {
	return Digest(contentaddr.Sum([]byte(t.Content)))
}

func (c AgentClaim) clone() AgentClaim {
	c.Provenance = c.Provenance.clone()
	c.Text = clonePtr(c.Text)
	return c
}

func cloneAgentClaims(in []AgentClaim) []AgentClaim {
	if in == nil {
		return nil
	}
	out := make([]AgentClaim, len(in))
	for i, c := range in {
		out[i] = c.clone()
	}
	return out
}

func (c AgentClaim) Validate() error {
	if c.Label == "" {
		return fmt.Errorf("agent claim label: %w", ErrEmptyField)
	}
	if c.Artifact == "" {
		return fmt.Errorf("agent claim %q artifact_id: %w", c.Label, ErrEmptyID)
	}
	if c.Digest == "" {
		return fmt.Errorf("agent claim %q digest: %w", c.Label, ErrEmptyField)
	}
	if err := c.Provenance.Validate(); err != nil {
		return fmt.Errorf("agent claim %q: %w", c.Label, err)
	}
	if c.Provenance.ProducerClass != ProducerAgent {
		return fmt.Errorf("agent claim %q producer_class %q: %w", c.Label, c.Provenance.ProducerClass, ErrNonAgentClaim)
	}
	if c.Text != nil {
		if c.Provenance.SensitivityClass == SensitivityHigh {
			return fmt.Errorf("agent claim %q sensitivity_class %q: %w", c.Label, c.Provenance.SensitivityClass, ErrHighSensitivityClaimText)
		}
		if !c.Text.MediaType.valid() {
			return fmt.Errorf("agent claim %q text media_type %q: %w", c.Label, c.Text.MediaType, ErrInvalidClaimMediaType)
		}
		if c.Text.Content == "" {
			return fmt.Errorf("agent claim %q text content: %w", c.Label, ErrEmptyField)
		}
		if !utf8.ValidString(c.Text.Content) {
			return fmt.Errorf("agent claim %q: %w", c.Label, ErrClaimTextNotUTF8)
		}
		if len(c.Text.Content) > MaxClaimTextBytes {
			return fmt.Errorf("agent claim %q text content %d bytes: %w", c.Label, len(c.Text.Content), ErrClaimTextTooLarge)
		}
		if computed := c.Text.ComputeDigest(); c.Digest != computed {
			return fmt.Errorf("agent claim %q digest %q, text content resolves to %q: %w", c.Label, c.Digest, computed, ErrClaimTextDigestMismatch)
		}
	}
	if err := c.Metadata.Validate(); err != nil {
		return fmt.Errorf("agent claim %q: %w", c.Label, err)
	}
	if c.Metadata.Source != EvidenceSourceClaim {
		return fmt.Errorf("agent claim %q metadata source %q: %w", c.Label, c.Metadata.Source, ErrEvidenceSourceMismatch)
	}
	if c.Text != nil && string(c.Text.MediaType) != string(c.Metadata.MediaType) {
		return fmt.Errorf("agent claim %q text media_type %q, metadata media_type %q: %w",
			c.Label, c.Text.MediaType, c.Metadata.MediaType, ErrClaimTextMediaTypeMismatch)
	}
	if c.Text != nil && c.Metadata.SizeBytes != int64(len(c.Text.Content)) {
		return fmt.Errorf("agent claim %q size_bytes %d, text content %d bytes: %w",
			c.Label, c.Metadata.SizeBytes, len(c.Text.Content), ErrClaimTextSizeMismatch)
	}
	return nil
}

type SupersessionKind string

const (
	SupersessionBackupEncryptionWaiver SupersessionKind = "backup_encryption_waiver"
)

var AllSupersessionKinds = []SupersessionKind{SupersessionBackupEncryptionWaiver}

func (k SupersessionKind) valid() bool {
	switch k {
	case SupersessionBackupEncryptionWaiver:
		return true
	default:
		return false
	}
}

type BlockingSupersession struct {
	Kind         SupersessionKind `json:"kind"`
	RepositoryID int64            `json:"repository_id"`
}

func (s BlockingSupersession) Validate() error {
	switch s.Kind {
	case SupersessionBackupEncryptionWaiver:
		if s.RepositoryID <= 0 {
			return fmt.Errorf("blocking supersession repository_id %d: %w", s.RepositoryID, ErrNonPositive)
		}
		return nil
	}
	return fmt.Errorf("blocking supersession kind %q: %w", s.Kind, ErrInvalidSupersessionKind)
}

func (s BlockingSupersession) Supersedes(policy AdmissionPolicy) error {
	if err := s.Validate(); err != nil {
		return err
	}
	switch s.Kind {
	case SupersessionBackupEncryptionWaiver:
		if policy.BackupHealth != nil {
			if err := policy.BackupHealth.RequireHealthy(); err != nil {
				return fmt.Errorf("blocking supersession names repository %d under unhealthy encrypted backup: %w",
					s.RepositoryID, err)
			}
			return nil
		}
		if !waiverConfiguredFor(s.RepositoryID, policy) {
			return fmt.Errorf("blocking supersession names repository %d: %w",
				s.RepositoryID, ErrWaiverNotConfigured)
		}
		return nil
	}
	return fmt.Errorf("blocking supersession kind %q: %w", s.Kind, ErrInvalidSupersessionKind)
}

type ReadinessInvalidationReason string

const (
	ReadinessInvalidationHeadChanged     ReadinessInvalidationReason = "head_changed"
	ReadinessInvalidationBaseAdvanced    ReadinessInvalidationReason = "base_advanced"
	ReadinessInvalidationRetargeted      ReadinessInvalidationReason = "retargeted"
	ReadinessInvalidationIdentityChanged ReadinessInvalidationReason = "identity_changed"
)

var AllReadinessInvalidationReasons = []ReadinessInvalidationReason{
	ReadinessInvalidationHeadChanged,
	ReadinessInvalidationBaseAdvanced,
	ReadinessInvalidationRetargeted,
	ReadinessInvalidationIdentityChanged,
}

func (r ReadinessInvalidationReason) valid() bool {
	switch r {
	case ReadinessInvalidationHeadChanged, ReadinessInvalidationBaseAdvanced,
		ReadinessInvalidationRetargeted, ReadinessInvalidationIdentityChanged:
		return true
	default:
		return false
	}
}

type ReadinessInvalidation struct {
	Reason     ReadinessInvalidationReason `json:"reason"`
	Bound      string                      `json:"bound"`
	Observed   string                      `json:"observed"`
	ObservedAt time.Time                   `json:"observed_at"`
}

type ElapsedDeadline struct {
	Kind            ScheduleKind `json:"kind"`
	ArmedAt         time.Time    `json:"armed_at"`
	DeadlineSeconds int64        `json:"deadline_seconds"`
	ElapsedAt       time.Time    `json:"elapsed_at"`
}

func (d ElapsedDeadline) Validate() error {
	switch d.Kind {
	case SchedulePRChecksDeadline, ScheduleReviewWaitThreshold:
	default:
		return fmt.Errorf("elapsed deadline kind %q: %w", d.Kind, ErrInvalidElapsedDeadlineKind)
	}
	if d.DeadlineSeconds <= 0 {
		return fmt.Errorf("elapsed deadline seconds %d: %w", d.DeadlineSeconds, ErrNonPositive)
	}
	for name, t := range map[string]time.Time{"armed_at": d.ArmedAt, "elapsed_at": d.ElapsedAt} {
		if t.IsZero() {
			return fmt.Errorf("elapsed deadline %s: %w", name, ErrMissingTimestamp)
		}
		if t.Location() != time.UTC {
			return fmt.Errorf("elapsed deadline %s: %w", name, ErrTimestampNotUTC)
		}
	}
	if d.ElapsedAt.Before(d.ArmedAt.Add(time.Duration(d.DeadlineSeconds) * time.Second)) {
		return fmt.Errorf("elapsed deadline %s elapsed at %s: %w",
			d.Kind, d.ElapsedAt.Format(time.RFC3339Nano), ErrElapsedDeadlineEarly)
	}
	return nil
}

type PRReference struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

func (r PRReference) Validate() error {
	parts := strings.Split(r.Repo, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" ||
		parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." {
		return fmt.Errorf("pull request repo %q: %w", r.Repo, ErrPRReferenceInconsistent)
	}
	if r.Number <= 0 {
		return fmt.Errorf("pull request number %d: %w", r.Number, ErrNonPositive)
	}
	return nil
}

func (r ReadinessInvalidation) Validate() error {
	if !r.Reason.valid() {
		return fmt.Errorf("readiness invalidation reason %q: %w", r.Reason, ErrInvalidReadinessInvalidationReason)
	}
	for name, v := range map[string]string{"bound": r.Bound, "observed": r.Observed} {
		if v == "" {
			return fmt.Errorf("readiness invalidation %s: %w", name, ErrEmptyField)
		}
	}
	if r.Bound == r.Observed {
		return fmt.Errorf("readiness invalidation bound and observed both %q: %w",
			r.Bound, ErrReadinessInvalidationNotDivergent)
	}
	if r.ObservedAt.IsZero() {
		return fmt.Errorf("readiness invalidation observed_at: %w", ErrMissingTimestamp)
	}
	if r.ObservedAt.Location() != time.UTC {
		return fmt.Errorf("readiness invalidation observed_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

type AttentionItem struct {
	ID                               ItemID                              `json:"id"`
	ProjectID                        ProjectID                           `json:"project_id"`
	Subject                          Subject                             `json:"subject"`
	Type                             AttentionType                       `json:"type"`
	Priority                         Priority                            `json:"priority"`
	Reason                           string                              `json:"reason"`
	RequestedDecision                []Action                            `json:"requested_decision"`
	Recommendation                   *Recommendation                     `json:"recommendation"`
	DecisionSurface                  DecisionSurfaceRef                  `json:"decision_surface"`
	EvidenceSnapshot                 []Artifact                          `json:"evidence_snapshot"`
	AgentClaims                      []AgentClaim                        `json:"agent_claims"`
	ArtifactDigests                  []Digest                            `json:"artifact_digests"`
	PRHeadSHA                        string                              `json:"pr_head_sha"`
	PRReference                      *PRReference                        `json:"pr_reference"`
	Readiness                        *ReadinessSummary                   `json:"readiness"`
	ReadinessDetail                  *ReadinessDetail                    `json:"readiness_detail"`
	YieldHistory                     *ReviewYieldHistory                 `json:"yield_history"`
	CommitPlanNotice                 *CommitPlanNoticeReason             `json:"commit_plan_notice"`
	ScopeDecision                    *ScopeDecisionFacts                 `json:"scope_decision"`
	ReadinessInvalidation            *ReadinessInvalidation              `json:"readiness_invalidation"`
	ReviewRecoveryBinding            *ReviewRecoveryBinding              `json:"review_recovery_binding"`
	CodexReenrollmentRecoveryBinding *CodexReenrollmentRecoveryBinding   `json:"codex_reenrollment_recovery_binding"`
	ReviewConfigurationRecovery      *ReviewConfigurationRecoveryBinding `json:"review_configuration_recovery"`
	FindingAdjudication              *FindingAdjudicationBinding         `json:"finding_adjudication"`
	DisplayNames                     *DisplayNames                       `json:"display_names"`
	BillableCostSoFar                *CostSoFar                          `json:"billable_cost_so_far"`
	ExecutionFailure                 *ExecutionFailureFacts              `json:"execution_failure"`
	InterpretationFailure            *InterpretationFailureFacts         `json:"interpretation_failure"`
	PublishBlock                     *PublishBlockFacts                  `json:"publish_block"`
	DiffStats                        *DiffStats                          `json:"diff_stats"`
	BlockedOn                        *BlockedWait                        `json:"blocked_on"`
	HealthDiagnostic                 *HealthDiagnostic                   `json:"health_diagnostic"`
	ReviewDispute                    *ReviewDisputeBinding               `json:"review_dispute"`
	SpecRevision                     *SpecRevisionFacts                  `json:"spec_revision"`
	AgentQuestion                    *AgentQuestionFacts                 `json:"agent_question"`
	ReviewDiminishing                *ReviewDiminishingFacts             `json:"review_diminishing"`
	ReviewGuide                      *ReviewGuide                        `json:"review_guide"`
	ReviewGuideNotice                *ReviewGuideNotice                  `json:"review_guide_notice"`
	AlternateAgents                  []AlternateAgentOffer               `json:"alternate_agents"`
	ElapsedDeadlines                 []ElapsedDeadline                   `json:"elapsed_deadlines"`
	RequiredCheck                    *RequiredCheck                      `json:"required_check"`
	HostLossBinding                  *HostLossBinding                    `json:"host_loss_binding"`
	ItemVersion                      int                                 `json:"item_version"`
	InterruptionClass                InterruptionClass                   `json:"interruption_class"`
	ConversationID                   *ConversationID                     `json:"conversation_id"`
	Timing                           TimingSummary                       `json:"timing"`
	CreatedAt                        *time.Time                          `json:"created_at"`
	ExpiresWhen                      *time.Time                          `json:"expires_when"`
	DecidedAt                        *time.Time                          `json:"decided_at"`
	SurfaceFirstOpenedAt             *time.Time                          `json:"surface_first_opened_at"`
	Conclusion                       *Conclusion                         `json:"conclusion"`
	Posture                          *HealthPosture                      `json:"posture"`
	BlockingSupersession             *BlockingSupersession               `json:"blocking_supersession"`
	Status                           ItemStatus                          `json:"status"`
}

type AttentionItemInput struct {
	ID                               ItemID
	ProjectID                        ProjectID
	Subject                          Subject
	Type                             AttentionType
	Priority                         Priority
	Reason                           string
	RequestedDecision                []Action
	EvidenceSnapshot                 []Artifact
	AgentClaims                      []AgentClaim
	PRHeadSHA                        string
	PRReference                      *PRReference
	Readiness                        *ReadinessSummary
	ReadinessDetail                  *ReadinessDetail
	YieldHistory                     *ReviewYieldHistory
	CommitPlanNotice                 *CommitPlanNoticeReason
	ScopeDecision                    *ScopeDecisionFacts
	ReviewRecoveryBinding            *ReviewRecoveryBinding
	CodexReenrollmentRecoveryBinding *CodexReenrollmentRecoveryBinding
	ReviewConfigurationRecovery      *ReviewConfigurationRecoveryBinding
	FindingAdjudication              *FindingAdjudicationBinding
	DisplayNames                     *DisplayNames
	BillableCostSoFar                *CostSoFar
	ExecutionFailure                 *ExecutionFailureFacts
	InterpretationFailure            *InterpretationFailureFacts
	PublishBlock                     *PublishBlockFacts
	DiffStats                        *DiffStats
	BlockedOn                        *BlockedWait
	HealthDiagnostic                 *HealthDiagnostic
	ReviewDispute                    *ReviewDisputeBinding
	SpecRevision                     *SpecRevisionFacts
	AgentQuestion                    *AgentQuestionFacts
	ReviewDiminishing                *ReviewDiminishingFacts
	ReviewGuide                      *ReviewGuide
	ReviewGuideNotice                *ReviewGuideNotice
	AlternateAgents                  []AlternateAgentOffer
	HostLossBinding                  *HostLossBinding
	ItemVersion                      int
	InterruptionClass                InterruptionClass
	ConversationID                   *ConversationID
	CreatedAt                        *time.Time
	ExpiresWhen                      *time.Time
	Posture                          *HealthPosture
	BlockingSupersession             *BlockingSupersession
	Status                           ItemStatus
}

func NewAttentionItem(in AttentionItemInput, approvedRecipes map[Digest]bool) (AttentionItem, error) {
	subject := in.Subject
	subject.RunID = clonePtr(in.Subject.RunID)
	subject.TaskID = clonePtr(in.Subject.TaskID)
	item := AttentionItem{
		ID:                               in.ID,
		ProjectID:                        in.ProjectID,
		Subject:                          subject,
		Type:                             in.Type,
		Priority:                         in.Priority,
		Reason:                           in.Reason,
		RequestedDecision:                slices.Clone(in.RequestedDecision),
		EvidenceSnapshot:                 cloneArtifacts(in.EvidenceSnapshot),
		AgentClaims:                      cloneAgentClaims(in.AgentClaims),
		PRHeadSHA:                        in.PRHeadSHA,
		PRReference:                      clonePtr(in.PRReference),
		Readiness:                        clonePtr(in.Readiness),
		ReadinessDetail:                  cloneReadinessDetail(in.ReadinessDetail),
		YieldHistory:                     cloneReviewYieldHistory(in.YieldHistory),
		CommitPlanNotice:                 clonePtr(in.CommitPlanNotice),
		ScopeDecision:                    cloneScopeDecisionFacts(in.ScopeDecision),
		ReviewRecoveryBinding:            clonePtr(in.ReviewRecoveryBinding),
		CodexReenrollmentRecoveryBinding: clonePtr(in.CodexReenrollmentRecoveryBinding),
		ReviewConfigurationRecovery:      clonePtr(in.ReviewConfigurationRecovery),
		FindingAdjudication:              cloneFindingAdjudicationBinding(in.FindingAdjudication),
		DisplayNames:                     clonePtr(in.DisplayNames),
		BillableCostSoFar:                clonePtr(in.BillableCostSoFar),
		ExecutionFailure:                 cloneExecutionFailureFacts(in.ExecutionFailure),
		InterpretationFailure:            clonePtr(in.InterpretationFailure),
		PublishBlock:                     clonePublishBlockFacts(in.PublishBlock),
		DiffStats:                        clonePtr(in.DiffStats),
		BlockedOn:                        cloneBlockedWait(in.BlockedOn),
		HealthDiagnostic:                 clonePtr(in.HealthDiagnostic),
		ReviewDispute:                    cloneReviewDisputeBinding(in.ReviewDispute),
		SpecRevision:                     cloneSpecRevisionFacts(in.SpecRevision),
		AgentQuestion:                    cloneAgentQuestionFacts(in.AgentQuestion),
		ReviewDiminishing:                cloneReviewDiminishingFacts(in.ReviewDiminishing),
		ReviewGuide:                      cloneReviewGuide(in.ReviewGuide),
		ReviewGuideNotice:                cloneReviewGuideNotice(in.ReviewGuideNotice),
		AlternateAgents:                  slices.Clone(in.AlternateAgents),
		HostLossBinding:                  in.HostLossBinding.clone(),
		ItemVersion:                      in.ItemVersion,
		InterruptionClass:                in.InterruptionClass,
		ConversationID:                   clonePtr(in.ConversationID),
		CreatedAt:                        clonePtr(in.CreatedAt),
		ExpiresWhen:                      clonePtr(in.ExpiresWhen),
		Posture:                          clonePtr(in.Posture),
		BlockingSupersession:             clonePtr(in.BlockingSupersession),
		Status:                           in.Status,
	}
	if item.ExpiresWhen != nil {
		utc := item.ExpiresWhen.UTC()
		item.ExpiresWhen = &utc
	}
	item.ArtifactDigests = bindingDigests(item.EvidenceSnapshot, item.AgentClaims, item.FindingAdjudication)
	if err := item.Validate(); err != nil {
		return AttentionItem{}, err
	}
	for idx := range item.EvidenceSnapshot {
		item.EvidenceSnapshot[idx].PublishEligible = computePublishEligible(item.EvidenceSnapshot[idx].Provenance, approvedRecipes)
		if err := EligibleForEvidenceSnapshot(item.EvidenceSnapshot[idx], approvedRecipes); err != nil {
			return AttentionItem{}, err
		}
	}
	return item, nil
}

func cloneReadinessDetail(detail *ReadinessDetail) *ReadinessDetail {
	if detail == nil {
		return nil
	}
	cloned := *detail
	cloned.HandoffMerge = clonePtr(detail.HandoffMerge)
	cloned.Requirements = slices.Clone(detail.Requirements)
	for index := range cloned.Requirements {
		cloned.Requirements[index].ProofRecipeDigest = clonePtr(detail.Requirements[index].ProofRecipeDigest)
		cloned.Requirements[index].Waiver = clonePtr(detail.Requirements[index].Waiver)
	}
	return &cloned
}

func cloneReviewYieldHistory(history *ReviewYieldHistory) *ReviewYieldHistory {
	if history == nil {
		return nil
	}
	cloned := *history
	cloned.Rounds = cloneReviewYieldRounds(history.Rounds)
	return &cloned
}

func cloneExecutionFailureFacts(facts *ExecutionFailureFacts) *ExecutionFailureFacts {
	if facts == nil {
		return nil
	}
	cloned := *facts
	cloned.OfferedManifests = slices.Clone(facts.OfferedManifests)
	cloned.Admitted = cloneAdmissionFacts(facts.Admitted)
	return &cloned
}

func (i AttentionItem) Validate() error {
	if i.ScopeDecision != nil {
		if i.Type != AttentionReadyForFinalReview || i.ScopeDecision.HeadSHA != i.PRHeadSHA {
			return ErrCardFactInconsistent
		}
		if err := i.ScopeDecision.Validate(); err != nil {
			return err
		}
	}
	if i.ID == "" {
		return fmt.Errorf("item id: %w", ErrEmptyID)
	}
	if i.ProjectID == "" {
		return fmt.Errorf("item %s project_id: %w", i.ID, ErrEmptyID)
	}
	if !i.Type.valid() {
		return fmt.Errorf("item type %q: %w", i.Type, ErrUnknownAttentionType)
	}
	if err := i.Subject.Validate(); err != nil {
		return err
	}
	if !i.Priority.valid() {
		return fmt.Errorf("item priority %q: %w", i.Priority, ErrInvalidPriority)
	}
	if !i.InterruptionClass.valid() {
		return fmt.Errorf("item interruption_class %q: %w", i.InterruptionClass, ErrInvalidInterruptionClass)
	}
	if !i.Status.valid() {
		return fmt.Errorf("item status %q: %w", i.Status, ErrInvalidItemStatus)
	}
	if i.Type == AttentionBlocked && i.Status == StatusOpen {
		return fmt.Errorf("item %s type %q: %w", i.ID, i.Type, ErrRetiredItemTypeOpen)
	}
	if i.ConversationID != nil && *i.ConversationID == "" {
		return fmt.Errorf("item %s conversation_id: %w", i.ID, ErrEmptyID)
	}
	if i.CreatedAt != nil {
		if i.CreatedAt.IsZero() {
			return fmt.Errorf("item %s created_at: %w", i.ID, ErrMissingTimestamp)
		}
		if i.CreatedAt.Location() != time.UTC {
			return fmt.Errorf("item %s created_at: %w", i.ID, ErrTimestampNotUTC)
		}
	}
	if i.ExpiresWhen != nil {
		if i.ExpiresWhen.IsZero() {
			return fmt.Errorf("item %s expires_when: %w", i.ID, ErrMissingTimestamp)
		}
		if i.ExpiresWhen.Location() != time.UTC {
			return fmt.Errorf("item %s expires_when: %w", i.ID, ErrTimestampNotUTC)
		}
	}
	if i.CommitPlanNotice != nil && !i.CommitPlanNotice.valid() {
		return fmt.Errorf("item %s commit_plan_notice %q: %w", i.ID, *i.CommitPlanNotice, ErrInvalidCommitPlanNotice)
	}
	if i.PRReference == nil {
		if i.Type == AttentionReadyForFinalReview {
			return fmt.Errorf("item %s type %q has no pr reference: %w",
				i.ID, i.Type, ErrPRReferenceInconsistent)
		}
	} else {
		if i.Type != AttentionReadyForFinalReview && i.Type != AttentionPublishBlocked {
			return fmt.Errorf("item %s type %q carries a pr reference: %w",
				i.ID, i.Type, ErrPRReferenceInconsistent)
		}
		if err := i.PRReference.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
	}
	if i.Readiness != nil {
		if i.Type != AttentionReadyForFinalReview {
			return fmt.Errorf("item %s type %q carries readiness: %w",
				i.ID, i.Type, ErrReadinessSummaryInconsistent)
		}
		if err := i.Readiness.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
	}
	if i.ReadinessDetail != nil {
		if i.Type != AttentionReadyForFinalReview {
			return fmt.Errorf("item %s type %q carries readiness detail: %w",
				i.ID, i.Type, ErrReadinessDetailInconsistent)
		}
		if err := i.ReadinessDetail.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
		if i.Readiness == nil {
			return fmt.Errorf("item %s readiness detail without a summary: %w",
				i.ID, ErrReadinessDetailInconsistent)
		}
		if i.ReadinessDetail.EvaluationSetDigest != i.Readiness.EvaluationSetDigest {
			return fmt.Errorf("item %s readiness detail evaluation set %q against summary %q: %w",
				i.ID, i.ReadinessDetail.EvaluationSetDigest, i.Readiness.EvaluationSetDigest,
				ErrReadinessDetailInconsistent)
		}
		if class := i.ReadinessDetail.Class(); class != i.Readiness.Class {
			return fmt.Errorf("item %s readiness detail implies %q against summary %q: %w",
				i.ID, class, i.Readiness.Class, ErrReadinessDetailInconsistent)
		}
		if i.ReadinessDetail.CandidateHead != i.PRHeadSHA {
			return fmt.Errorf("item %s readiness detail head %q against pr head %q: %w",
				i.ID, i.ReadinessDetail.CandidateHead, i.PRHeadSHA, ErrReadinessDetailInconsistent)
		}
	}
	if i.YieldHistory != nil {
		if i.Type != AttentionReadyForFinalReview && i.Type != AttentionReviewDiminishing {
			return fmt.Errorf("item %s type %q carries yield history: %w",
				i.ID, i.Type, ErrReviewYieldHistoryInconsistent)
		}
		if err := i.YieldHistory.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
	}
	if i.ReviewRecoveryBinding == nil {
		if i.Type == AttentionReviewContradiction {
			return fmt.Errorf("item %s: %w", i.ID, ErrReviewRecoveryBindingMissing)
		}
	} else {
		if i.Type != AttentionReviewContradiction {
			return fmt.Errorf("item %s type %q carries a review recovery binding: %w",
				i.ID, i.Type, ErrReviewRecoveryBindingOutsideItem)
		}
		if err := i.ReviewRecoveryBinding.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
		if i.Subject.Type != SubjectRun || i.Subject.RunID == nil ||
			*i.Subject.RunID != i.ReviewRecoveryBinding.RunID ||
			i.Subject.ID != SubjectID(i.ReviewRecoveryBinding.RunID) ||
			i.PRHeadSHA != i.ReviewRecoveryBinding.HeadSHA {
			return fmt.Errorf("item %s recovery binding disagrees with its subject or head: %w",
				i.ID, ErrReviewRecoveryBindingMismatch)
		}
	}
	if i.ReviewConfigurationRecovery == nil {
		if i.Type == AttentionReviewConfiguration {
			return fmt.Errorf("item %s: %w", i.ID, ErrReviewConfigRecoveryBindingMissing)
		}
	} else {
		if i.Type != AttentionReviewConfiguration {
			return fmt.Errorf("item %s type %q carries a review configuration recovery binding: %w",
				i.ID, i.Type, ErrReviewConfigRecoveryBindingOutsideItem)
		}
		if err := i.ReviewConfigurationRecovery.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
		if i.Subject.Type != SubjectRun || i.Subject.RunID == nil ||
			*i.Subject.RunID != i.ReviewConfigurationRecovery.RunID ||
			i.Subject.ID != SubjectID(i.ReviewConfigurationRecovery.RunID) ||
			i.PRHeadSHA != i.ReviewConfigurationRecovery.HeadSHA {
			return fmt.Errorf("item %s configuration recovery binding disagrees with its subject or head: %w",
				i.ID, ErrReviewConfigRecoveryBindingMismatch)
		}
	}
	if i.FindingAdjudication == nil {
		if i.Type == AttentionFindingAdjudication {
			return fmt.Errorf("item %s: %w", i.ID, ErrFindingAdjudicationBindingMissing)
		}
	} else {
		if i.Type != AttentionFindingAdjudication {
			return fmt.Errorf("item %s type %q carries a finding adjudication binding: %w",
				i.ID, i.Type, ErrFindingAdjudicationBindingOutsideItem)
		}
		if err := i.FindingAdjudication.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
		if i.Subject.Type != SubjectRun || i.Subject.RunID == nil ||
			*i.Subject.RunID != i.FindingAdjudication.RunID ||
			i.Subject.ID != SubjectID(i.FindingAdjudication.RunID) {
			return fmt.Errorf("item %s finding adjudication binding disagrees with its subject: %w",
				i.ID, ErrFindingAdjudicationBindingMismatch)
		}
		if i.Offers(ActionChooseAlternativeRoute) &&
			!i.FindingAdjudication.hasOfferedAlternative() {
			return fmt.Errorf("item %s offers choose_alternative_route without an offered alternative: %w",
				i.ID, ErrFindingAdjudicationBindingMismatch)
		}
	}
	if i.DisplayNames != nil {
		if err := i.DisplayNames.Validate(); err != nil {
			return fmt.Errorf("item %s display_names: %w", i.ID, err)
		}
	}
	if i.BillableCostSoFar != nil {
		if i.Type != AttentionReviewDiminishing {
			return fmt.Errorf("item %s type %q carries billable cost: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.BillableCostSoFar.Validate(); err != nil {
			return fmt.Errorf("item %s billable_cost_so_far: %w", i.ID, err)
		}
	}
	if i.ReviewDiminishing != nil {
		if i.Type != AttentionReviewDiminishing {
			return fmt.Errorf("item %s type %q carries review diminishing facts: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.ReviewDiminishing.Validate(); err != nil {
			return fmt.Errorf("item %s review_diminishing: %w", i.ID, err)
		}
	}
	if i.ReviewGuide != nil {
		if err := i.validateReviewGuide(); err != nil {
			return err
		}
	}
	if i.ReviewGuideNotice != nil {
		if err := i.validateReviewGuideNotice(); err != nil {
			return err
		}
	}
	if i.ExecutionFailure != nil {
		if i.Type != AttentionExecutionFailure {
			return fmt.Errorf("item %s type %q carries execution failure facts: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.ExecutionFailure.Validate(); err != nil {
			return fmt.Errorf("item %s execution_failure: %w", i.ID, err)
		}
		if i.Subject.Type != SubjectRun || i.Subject.RunID == nil {
			return fmt.Errorf("item %s execution failure has no run subject: %w",
				i.ID, ErrCardFactInconsistent)
		}
		offersRetry := i.Offers(ActionRetryWithCapability)
		if offersRetry != (len(i.ExecutionFailure.OfferedManifests) > 0) {
			return fmt.Errorf("item %s capability retry offer disagrees with offered manifests: %w",
				i.ID, ErrCardFactInconsistent)
		}
	} else if i.Offers(ActionRetryWithCapability) {
		return fmt.Errorf("item %s offers capability retry without execution failure facts: %w",
			i.ID, ErrCardFactInconsistent)
	}
	if err := i.validateAlternateAgents(); err != nil {
		return err
	}
	if i.InterpretationFailure != nil {
		if i.Type != AttentionExecutionFailure {
			return fmt.Errorf("item %s type %q carries interpretation failure facts: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.InterpretationFailure.Validate(); err != nil {
			return fmt.Errorf("item %s interpretation_failure: %w", i.ID, err)
		}
		if i.Subject.Type != SubjectRun || i.Subject.RunID == nil {
			return fmt.Errorf("item %s interpretation failure has no run subject: %w",
				i.ID, ErrCardFactInconsistent)
		}
		if i.ExecutionFailure != nil {
			return fmt.Errorf("item %s carries both execution and interpretation failure facts: %w",
				i.ID, ErrCardFactInconsistent)
		}
	}
	if i.PublishBlock != nil {
		if i.Type != AttentionPublishBlocked {
			return fmt.Errorf("item %s type %q carries publish block facts: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.PublishBlock.Validate(); err != nil {
			return fmt.Errorf("item %s publish_block: %w", i.ID, err)
		}
	}
	if i.DiffStats != nil {
		if i.Type != AttentionReadyForFinalReview {
			return fmt.Errorf("item %s type %q carries diff stats: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.DiffStats.Validate(); err != nil {
			return fmt.Errorf("item %s diff_stats: %w", i.ID, err)
		}
		if i.DiffStats.HeadSHA != i.PRHeadSHA {
			return fmt.Errorf("item %s diff head %q != pr head %q: %w",
				i.ID, i.DiffStats.HeadSHA, i.PRHeadSHA, ErrCardFactInconsistent)
		}
	}
	if i.BlockedOn != nil {
		if i.Type != AttentionBlocked {
			return fmt.Errorf("item %s type %q carries blocked wait facts: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.BlockedOn.Validate(); err != nil {
			return fmt.Errorf("item %s blocked_on: %w", i.ID, err)
		}
		if i.CreatedAt != nil && i.BlockedOn.Since.After(*i.CreatedAt) {
			return fmt.Errorf("item %s wait started after item creation: %w",
				i.ID, ErrCardFactInconsistent)
		}
	}
	if i.HealthDiagnostic != nil {
		if i.Type != AttentionSystemHealth {
			return fmt.Errorf("item %s type %q carries a health diagnostic: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.HealthDiagnostic.Validate(); err != nil {
			return fmt.Errorf("item %s health_diagnostic: %w", i.ID, err)
		}
	}
	if i.Type == AttentionReviewDispute && slices.Contains(i.RequestedDecision, ActionAdjudicateFindings) &&
		(i.ReviewDispute == nil || len(i.ReviewDispute.Findings) == 0 ||
			i.ID != ProductionFindingAdjudicationItemID(i.ReviewDispute.RunID, i.ReviewDispute.Round, 1)) {
		return ErrCardFactInconsistent
	}
	if i.ReviewDispute != nil {
		if i.Type != AttentionReviewDispute {
			return fmt.Errorf("item %s type %q carries a review dispute binding: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.ReviewDispute.Validate(); err != nil {
			return fmt.Errorf("item %s review_dispute: %w", i.ID, err)
		}
		if i.Subject.Type != SubjectRun || i.Subject.RunID == nil ||
			*i.Subject.RunID != i.ReviewDispute.RunID ||
			i.Subject.ID != SubjectID(i.ReviewDispute.RunID) {
			return fmt.Errorf("item %s review dispute disagrees with subject: %w",
				i.ID, ErrCardFactInconsistent)
		}
	}
	if i.SpecRevision != nil {
		if i.Type != AttentionSpecApproval {
			return fmt.Errorf("item %s type %q carries spec revision facts: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.SpecRevision.Validate(); err != nil {
			return fmt.Errorf("item %s spec_revision: %w", i.ID, err)
		}
		if i.Subject.Type != SubjectRun || i.Subject.RunID == nil ||
			i.Subject.ID != SubjectID(*i.Subject.RunID) || i.SpecRevision.PriorItemID == i.ID {
			return fmt.Errorf("item %s spec revision disagrees with subject or prior item: %w",
				i.ID, ErrCardFactInconsistent)
		}
		matchingClaims := 0
		for _, claim := range i.AgentClaims {
			if claim.Label == "Addressals" && claim.Digest == i.SpecRevision.AddressalsDigest {
				matchingClaims++
			}
		}
		if matchingClaims != 1 {
			return fmt.Errorf("item %s spec revision has %d matching Addressals claims: %w",
				i.ID, matchingClaims, ErrCardFactInconsistent)
		}
	}
	if i.AgentQuestion != nil {
		if i.AgentQuestion.ScopeConflict != nil && i.PRHeadSHA != i.AgentQuestion.ScopeConflict.HeadSHA {
			return ErrCardFactInconsistent
		}
		if i.Type != AttentionAgentQuestion {
			return fmt.Errorf("item %s type %q carries agent question facts: %w",
				i.ID, i.Type, ErrCardFactOutsideItem)
		}
		if err := i.AgentQuestion.Validate(); err != nil {
			return fmt.Errorf("item %s agent_question: %w", i.ID, err)
		}
		expectedDigest, err := i.AgentQuestion.ComputeDigest()
		if err != nil {
			return fmt.Errorf("item %s agent_question digest: %w", i.ID, err)
		}
		if i.Subject.Type != SubjectRun || i.Subject.RunID == nil ||
			i.Subject.ID != SubjectID(*i.Subject.RunID) {
			return fmt.Errorf("item %s agent question has no run subject: %w",
				i.ID, ErrCardFactInconsistent)
		}
		questionClaims := 0
		for _, claim := range i.AgentClaims {
			if claim.Label == AgentQuestionClaimLabel &&
				claim.Provenance.ProducerInvocationID == i.AgentQuestion.InvocationID &&
				claim.Digest == expectedDigest {
				questionClaims++
			}
		}
		if questionClaims != 1 {
			return fmt.Errorf("item %s agent question has %d digest-bound Question claims from its invocation: %w",
				i.ID, questionClaims, ErrCardFactInconsistent)
		}
	} else if i.Type == AttentionAgentQuestion {
		return fmt.Errorf("item %s agent question has no facts: %w", i.ID, ErrCardFactInconsistent)
	}
	if i.CodexReenrollmentRecoveryBinding != nil {
		if i.Type != AttentionSystemHealth {
			return fmt.Errorf("item %s type %q carries a codex re-enrollment recovery binding: %w",
				i.ID, i.Type, ErrCodexReenrollmentBindingOutsideItem)
		}
		if err := i.CodexReenrollmentRecoveryBinding.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
		if !i.Offers(ActionResolveReenrollment) {
			return fmt.Errorf("item %s codex re-enrollment binding has no recovery action: %w",
				i.ID, ErrCodexReenrollmentBindingMismatch)
		}
	} else if i.Type == AttentionSystemHealth && i.Offers(ActionResolveReenrollment) {
		return fmt.Errorf("item %s offers codex re-enrollment recovery without a binding: %w",
			i.ID, ErrCodexReenrollmentBindingMissing)
	}
	if err := i.validateHostLoss(); err != nil {
		return err
	}
	if i.Posture == nil {
		if i.Type == AttentionSystemHealth {
			return fmt.Errorf("item %s type %q has no health posture: %w",
				i.ID, i.Type, ErrHealthPostureInconsistent)
		}
	} else {
		if i.Type != AttentionSystemHealth {
			return fmt.Errorf("item %s type %q carries a health posture: %w",
				i.ID, i.Type, ErrHealthPostureInconsistent)
		}
		if !i.Posture.valid() {
			return fmt.Errorf("item %s health posture %q: %w",
				i.ID, *i.Posture, ErrInvalidHealthPosture)
		}
	}
	if i.BlockingSupersession != nil {
		if i.Type != AttentionSystemHealth {
			return fmt.Errorf("item %s type %q carries a blocking supersession: %w",
				i.ID, i.Type, ErrSupersessionOutsideSystemHealth)
		}
		if i.Posture == nil || *i.Posture != HealthPostureBlocking {
			return fmt.Errorf("item %s posture cannot carry a blocking supersession: %w",
				i.ID, ErrSupersessionOnAdvisoryHealth)
		}
		if err := i.BlockingSupersession.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
	}
	if i.ReadinessInvalidation != nil {
		if i.Type != AttentionReadyForFinalReview {
			return fmt.Errorf("item %s type %q carries a readiness invalidation: %w",
				i.ID, i.Type, ErrReadinessInvalidationOutsideReview)
		}
		if i.Status != StatusSuperseded {
			return fmt.Errorf("item %s status %q carries a readiness invalidation: %w",
				i.ID, i.Status, ErrReadinessInvalidationNotSuperseded)
		}
		if err := i.ReadinessInvalidation.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
	}
	if err := i.validateElapsedDeadlines(); err != nil {
		return err
	}
	if err := i.validateRequiredCheck(); err != nil {
		return err
	}
	if i.DecidedAt != nil {
		if i.DecidedAt.IsZero() {
			return fmt.Errorf("item %s decided_at: %w", i.ID, ErrMissingTimestamp)
		}
		if i.DecidedAt.Location() != time.UTC {
			return fmt.Errorf("item %s decided_at: %w", i.ID, ErrTimestampNotUTC)
		}
	}
	if i.SurfaceFirstOpenedAt != nil {
		if err := requireUTC(*i.SurfaceFirstOpenedAt, fmt.Sprintf("item %s surface_first_opened_at", i.ID)); err != nil {
			return err
		}
	}
	if err := i.validateConclusion(); err != nil {
		return err
	}
	if err := i.Timing.Validate(); err != nil {
		return fmt.Errorf("item %s: %w", i.ID, err)
	}
	if i.ItemVersion < 1 {
		return fmt.Errorf("item %s item_version %d: %w", i.ID, i.ItemVersion, ErrNonPositive)
	}
	if err := i.DecisionSurface.Validate(); err != nil {
		return fmt.Errorf("item %s: %w", i.ID, err)
	}
	if i.Recommendation != nil {
		if err := i.Recommendation.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
		if !i.Offers(i.Recommendation.Action) {
			return fmt.Errorf("item %s recommendation action %q is not offered: %w", i.ID, i.Recommendation.Action, ErrInvalidAction)
		}
		if p := i.Recommendation.Provenance.AgentJudgment; p != nil &&
			!slices.Contains(i.ArtifactDigests, p.ArtifactDigest) {
			return fmt.Errorf("item %s recommendation artifact %q is not bound: %w", i.ID, p.ArtifactDigest, ErrBindingMismatch)
		}
	}
	for _, a := range i.RequestedDecision {
		if !a.valid() {
			return fmt.Errorf("item action %q: %w", a, ErrInvalidAction)
		}
	}
	evidenceIDs := make(map[ArtifactID]struct{}, len(i.EvidenceSnapshot))
	for _, a := range i.EvidenceSnapshot {
		if err := a.Validate(); err != nil {
			return err
		}
		if a.Provenance.ProducerClass == ProducerAgent {
			return fmt.Errorf("evidence artifact %s: %w", a.ID, ErrAgentArtifactInEvidence)
		}
		if a.Provenance.HeadBinding == HeadBound && i.PRHeadSHA != "" && a.Provenance.SourceHeadSHA != i.PRHeadSHA {
			return fmt.Errorf("evidence artifact %s head %q, want %q: %w", a.ID, a.Provenance.SourceHeadSHA, i.PRHeadSHA, ErrEvidenceHeadMismatch)
		}
		if _, dup := evidenceIDs[a.ID]; dup {
			return fmt.Errorf("evidence artifact %s: %w", a.ID, ErrDuplicate)
		}
		evidenceIDs[a.ID] = struct{}{}
	}
	claimDigests := make(map[ArtifactID]Digest, len(i.AgentClaims))
	for _, c := range i.AgentClaims {
		if err := c.Validate(); err != nil {
			return err
		}
		if _, isEvidence := evidenceIDs[c.Artifact]; isEvidence {
			return fmt.Errorf("agent claim %q reuses evidence artifact id %s: %w", c.Label, c.Artifact, ErrArtifactIdentityConflict)
		}
		if d, seen := claimDigests[c.Artifact]; seen && d != c.Digest {
			return fmt.Errorf("agent claim artifact %s maps to two digests: %w", c.Artifact, ErrArtifactIdentityConflict)
		}
		claimDigests[c.Artifact] = c.Digest
	}
	if want := bindingDigests(i.EvidenceSnapshot, i.AgentClaims, i.FindingAdjudication); !slices.Equal(i.ArtifactDigests, want) {
		return fmt.Errorf("item %s artifact_digests %v, rendered digests resolve to %v: %w", i.ID, i.ArtifactDigests, want, ErrBindingMismatch)
	}
	return nil
}

func bindingDigests(
	evidence []Artifact, claims []AgentClaim, adjudication *FindingAdjudicationBinding,
) []Digest {
	out := make([]Digest, 0, len(evidence)+len(claims)+1)
	for _, a := range evidence {
		out = append(out, a.Digest)
	}
	for _, c := range claims {
		out = append(out, c.Digest)
	}
	if adjudication != nil {
		out = append(out, adjudication.AdjudicationDigest)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (i AttentionItem) validateElapsedDeadlines() error {
	if i.ElapsedDeadlines == nil {
		return nil
	}
	if i.Type != AttentionReadyForFinalReview {
		return fmt.Errorf("item %s type %q carries elapsed deadlines: %w", i.ID, i.Type, ErrCardFactOutsideItem)
	}
	if len(i.ElapsedDeadlines) == 0 {
		return fmt.Errorf("item %s elapsed_deadlines: %w", i.ID, ErrEmptyField)
	}
	seen := make(map[ScheduleKind]bool, len(i.ElapsedDeadlines))
	for _, d := range i.ElapsedDeadlines {
		if err := d.Validate(); err != nil {
			return fmt.Errorf("item %s: %w", i.ID, err)
		}
		if seen[d.Kind] {
			return fmt.Errorf("item %s elapsed deadline %s: %w", i.ID, d.Kind, ErrElapsedDeadlineRepeated)
		}
		seen[d.Kind] = true
	}
	return nil
}

func (i AttentionItem) validateAlternateAgents() error {
	offers := i.Offers(ActionRetryWithAlternateAgent)
	if offers != (i.AlternateAgents != nil) {
		return fmt.Errorf("item %s alternate agent offer disagrees with alternate_agents: %w",
			i.ID, ErrCardFactInconsistent)
	}
	if !offers {
		return nil
	}
	switch i.Type {
	case AttentionExecutionFailure, AttentionReviewDispute, AttentionReviewConfiguration:
	default:
		return fmt.Errorf("item %s type %q carries alternate_agents: %w", i.ID, i.Type, ErrCardFactOutsideItem)
	}
	if i.Subject.Type != SubjectRun || i.Subject.RunID == nil {
		return fmt.Errorf("item %s alternate agent offer has no run subject: %w", i.ID, ErrCardFactInconsistent)
	}
	if err := ValidateAlternateAgentOffers(i.AlternateAgents); err != nil {
		return fmt.Errorf("item %s %w", i.ID, err)
	}
	return nil
}

func (i AttentionItem) Offers(a Action) bool {
	if a == ActionAdjudicateFindings && (i.Type != AttentionReviewDispute ||
		i.ReviewDispute == nil || len(i.ReviewDispute.Findings) == 0) {
		return false
	}
	return slices.Contains(i.RequestedDecision, a)
}

func (i AttentionItem) WithTiming(deliveries []AttentionDelivery) (AttentionItem, error) {
	seen := make(map[deliveryKey]struct{}, len(deliveries))
	for idx, d := range deliveries {
		if err := d.Validate(); err != nil {
			return AttentionItem{}, fmt.Errorf("timing delivery[%d]: %w", idx, err)
		}
		if d.ItemID != i.ID {
			return AttentionItem{}, fmt.Errorf("timing delivery[%d] item_id %q, want %q: %w", idx, d.ItemID, i.ID, ErrForeignDelivery)
		}
		k := deliveryKey{device: d.DeviceID, channel: d.Channel, attempt: d.Attempt}
		if _, dup := seen[k]; dup {
			return AttentionItem{}, fmt.Errorf("timing delivery[%d] duplicate attempt %s/%s/%d: %w", idx, d.DeviceID, d.Channel, d.Attempt, ErrDuplicate)
		}
		seen[k] = struct{}{}
	}
	i.Timing = TimingAggregates(deliveries)
	return i, nil
}

func (i AttentionItem) WithDecidedAt(t time.Time) (AttentionItem, error) {
	if t.IsZero() {
		return AttentionItem{}, fmt.Errorf("item %s decided_at: %w", i.ID, ErrMissingTimestamp)
	}
	if t.Location() != time.UTC {
		return AttentionItem{}, fmt.Errorf("item %s decided_at: %w", i.ID, ErrTimestampNotUTC)
	}
	if i.DecidedAt != nil {
		return AttentionItem{}, fmt.Errorf("item %s decided_at already recorded: %w", i.ID, ErrImmutableTransition)
	}
	i.DecidedAt = &t
	return i, nil
}

func (i *AttentionItem) CanonicalizeStoredRow() {
	if i.ExpiresWhen != nil {
		utc := i.ExpiresWhen.UTC()
		i.ExpiresWhen = &utc
	}
	if i.ExecutionFailure != nil {
		i.ExecutionFailure.Cause = CanonicalFailureCause(i.ExecutionFailure.Outcome, i.ExecutionFailure.Cause)
	}
}
