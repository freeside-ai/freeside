package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func validItemInput(typ domain.AttentionType) domain.AttentionItemInput {
	in := domain.AttentionItemInput{
		ID:        "item-1",
		ProjectID: "proj-1",
		Subject: domain.Subject{
			Type: domain.SubjectRun,
			ID:   "run-1",
		},
		Type:              typ,
		Priority:          domain.PriorityNormal,
		Reason:            "needs a decision",
		RequestedDecision: []domain.Action{domain.ActionStop},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionPlannedGate,
		Status:            domain.StatusOpen,
	}
	if typ == domain.AttentionBlocked {
		in.Status = domain.StatusSuperseded
	}
	if typ == domain.AttentionReviewContradiction {
		runID := domain.RunID("run-1")
		in.Subject.RunID = &runID
		in.PRHeadSHA = "head"
		in.RequestedDecision = []domain.Action{domain.ActionRecoverReview}
		in.ReviewRecoveryBinding = &domain.ReviewRecoveryBinding{
			RunID: runID, InvocationID: "review-1", Round: 1,
			BaseSHA: "base", HeadSHA: "head", FailureDigest: "sha256:failure",
		}
	}
	if typ == domain.AttentionReviewConfiguration {
		runID := domain.RunID("run-1")
		in.Subject.RunID = &runID
		in.PRHeadSHA = "head"
		in.RequestedDecision = []domain.Action{domain.ActionAdoptReviewConfiguration}
		in.ReviewConfigurationRecovery = &domain.ReviewConfigurationRecoveryBinding{
			RunID: runID, InvocationID: "review-1", Round: 2,
			BaseSHA: "base", HeadSHA: "head", FailureDigest: "sha256:failure",
			Repo: "acme/widgets", RepositoryID: 7,
			SupersededProfileDigest: "sha256:profile-superseded",
		}
	}
	if typ == domain.AttentionFindingAdjudication {
		runID := domain.RunID("run-1")
		confidence := domain.ConfidenceHigh
		in.Subject.RunID = &runID
		in.RequestedDecision = []domain.Action{
			domain.ActionAcceptRecommendedRoute, domain.ActionChooseAlternativeRoute,
			domain.ActionDiscuss, domain.ActionStop,
		}
		in.FindingAdjudication = &domain.FindingAdjudicationBinding{
			RunID: runID, Round: 2, AdjudicationDigest: "sha256:adjudication",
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
				OpenQuestions: []string{"Should this become a follow-up?"},
				Confidence:    &confidence,
				OfferedAlternatives: []domain.OfferedAlternative{{
					Route: domain.RouteDispute, Consequence: "ask a human to resolve the conflict",
				}},
			}},
		}
	}
	if typ == domain.AttentionAgentQuestion {
		runID := domain.RunID("run-1")
		in.Subject.RunID = &runID
		in.RequestedDecision = []domain.Action{domain.ActionAnswerAndRetry, domain.ActionStop}
		in.InterruptionClass = domain.InterruptionExceptional
		in.AgentQuestion = &domain.AgentQuestionFacts{
			Stage: domain.StageNameSpecification, InvocationID: "inv-specify-1",
			Decisions: validDecisions(),
		}
		in.AgentClaims = []domain.AgentClaim{agentQuestionClaim(in.AgentQuestion)}
	}
	if typ == domain.AttentionReadyForFinalReview {
		in.PRReference = &domain.PRReference{Repo: "owner/repo", Number: 123}
	}
	if typ == domain.AttentionSystemHealth {
		posture := domain.HealthPostureBlocking
		in.Posture = &posture
	}
	return in
}

func textClaims(text domain.ClaimText, digest domain.Digest) []domain.AgentClaim {
	if digest == "" {
		digest = text.ComputeDigest()
	}
	meta := claimMeta(domain.EvidenceMediaType(text.MediaType))
	meta.SizeBytes = int64(len(text.Content))
	return []domain.AgentClaim{{
		Label: "summary", Artifact: "art-1", Digest: digest,
		Text: &text, Provenance: provenance(domain.ProducerAgent, nil),
		Metadata: meta,
	}}
}

func TestNewAttentionItemTypes(t *testing.T) {
	if len(domain.AllAttentionTypes) != 14 {
		t.Fatalf("expected fourteen Phase 1 attention types, got %d", len(domain.AllAttentionTypes))
	}
	for _, typ := range domain.AllAttentionTypes {
		t.Run(string(typ), func(t *testing.T) {
			item, err := domain.NewAttentionItem(validItemInput(typ), nil)
			if err != nil {
				t.Fatalf("NewAttentionItem(%s): %v", typ, err)
			}
			if item.Type != typ {
				t.Errorf("Type = %q, want %q", item.Type, typ)
			}
		})
	}
}

func TestAttentionItemReadinessSummaryIsReadyScopedAndLegacyOptional(t *testing.T) {
	ready := validItemInput(domain.AttentionReadyForFinalReview)
	ready.Readiness = &domain.ReadinessSummary{
		Class: domain.ReadinessReadyDegraded, EvaluationSetDigest: "sha256:evaluation",
	}
	item, err := domain.NewAttentionItem(ready, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem(degraded ready): %v", err)
	}
	ready.Readiness.Class = domain.ReadinessReadyClean
	if item.Readiness.Class != domain.ReadinessReadyDegraded {
		t.Fatal("readiness summary aliases caller-owned input")
	}

	legacy := validItemInput(domain.AttentionReadyForFinalReview)
	if _, err := domain.NewAttentionItem(legacy, nil); err != nil {
		t.Fatalf("legacy nil readiness rejected: %v", err)
	}

	blocked := validItemInput(domain.AttentionReadyForFinalReview)
	blocked.Readiness = &domain.ReadinessSummary{
		Class: domain.ReadinessBlocked, EvaluationSetDigest: "sha256:evaluation",
	}
	if _, err := domain.NewAttentionItem(blocked, nil); !errors.Is(err, domain.ErrReadinessSummaryInconsistent) {
		t.Fatalf("blocked readiness error = %v, want ErrReadinessSummaryInconsistent", err)
	}

	wrongType := validItemInput(domain.AttentionSpecApproval)
	wrongType.Readiness = &domain.ReadinessSummary{
		Class: domain.ReadinessReadyClean, EvaluationSetDigest: "sha256:evaluation",
	}
	if _, err := domain.NewAttentionItem(wrongType, nil); !errors.Is(err, domain.ErrReadinessSummaryInconsistent) {
		t.Fatalf("non-ready readiness error = %v, want ErrReadinessSummaryInconsistent", err)
	}
}

func TestAttentionItemReviewYieldHistoryIsTypeScopedAndLegacyOptional(t *testing.T) {
	allowedTypes := []domain.AttentionType{
		domain.AttentionReadyForFinalReview,
		domain.AttentionReviewDiminishing,
	}
	for _, typ := range allowedTypes {
		t.Run(string(typ), func(t *testing.T) {
			in := validItemInput(typ)
			history := validReviewYieldHistory()
			in.YieldHistory = &history
			item, err := domain.NewAttentionItem(in, nil)
			if err != nil {
				t.Fatalf("NewAttentionItem(%s with yield): %v", typ, err)
			}
			in.YieldHistory.Rounds[0].NewFindings = 0
			if item.YieldHistory.Rounds[0].NewFindings != 2 {
				t.Fatal("yield history aliases caller-owned rounds")
			}

			legacy := validItemInput(typ)
			if _, err := domain.NewAttentionItem(legacy, nil); err != nil {
				t.Fatalf("nil yield history rejected: %v", err)
			}
		})
	}

	for _, typ := range domain.AllAttentionTypes {
		if slices.Contains(allowedTypes, typ) {
			continue
		}
		t.Run("reject_"+string(typ), func(t *testing.T) {
			in := validItemInput(typ)
			history := validReviewYieldHistory()
			in.YieldHistory = &history
			if _, err := domain.NewAttentionItem(in, nil); !errors.Is(err, domain.ErrReviewYieldHistoryInconsistent) {
				t.Fatalf("yield history error = %v, want ErrReviewYieldHistoryInconsistent", err)
			}
		})
	}
}

func TestAttentionItemPRReferenceIsExactAndTypeScoped(t *testing.T) {
	t.Run("ready item requires reference", func(t *testing.T) {
		in := validItemInput(domain.AttentionReadyForFinalReview)
		in.PRReference = nil
		if _, err := domain.NewAttentionItem(in, nil); !errors.Is(err, domain.ErrPRReferenceInconsistent) {
			t.Fatalf("NewAttentionItem = %v, want %v", err, domain.ErrPRReferenceInconsistent)
		}
	})
	type rule struct{ withReference, withoutReference bool }
	accepts := map[domain.AttentionType]rule{
		domain.AttentionReadyForFinalReview: {withReference: true},
		domain.AttentionPublishBlocked:      {withReference: true, withoutReference: true},
	}
	for _, typ := range domain.AllAttentionTypes {
		want, ok := accepts[typ]
		if !ok {
			want = rule{withoutReference: true}
		}
		for _, withReference := range []bool{true, false} {
			accepted := want.withoutReference
			name := string(typ) + " without reference"
			if withReference {
				accepted = want.withReference
				name = string(typ) + " with reference"
			}
			t.Run(name, func(t *testing.T) {
				in := validItemInput(typ)
				in.PRReference = nil
				if withReference {
					in.PRReference = &domain.PRReference{Repo: "owner/repo", Number: 123}
				}
				_, err := domain.NewAttentionItem(in, nil)
				if accepted && err != nil {
					t.Fatalf("NewAttentionItem = %v, want valid", err)
				}
				if !accepted && !errors.Is(err, domain.ErrPRReferenceInconsistent) {
					t.Fatalf("NewAttentionItem = %v, want %v", err, domain.ErrPRReferenceInconsistent)
				}
			})
		}
	}
	t.Run("publish_blocked reference must be well formed", func(t *testing.T) {
		in := validItemInput(domain.AttentionPublishBlocked)
		in.PRReference = &domain.PRReference{Repo: "owner/../repo", Number: 123}
		if _, err := domain.NewAttentionItem(in, nil); err == nil {
			t.Fatal("NewAttentionItem succeeded, want invalid PR reference")
		}
	})
	for name, reference := range map[string]domain.PRReference{
		"empty repo":      {Number: 123},
		"extra path":      {Repo: "owner/other/repo", Number: 123},
		"path traversal":  {Repo: "owner/../repo", Number: 123},
		"dot-dot owner":   {Repo: "../repo", Number: 123},
		"dot owner":       {Repo: "./repo", Number: 123},
		"dot-dot name":    {Repo: "owner/..", Number: 123},
		"dot name":        {Repo: "owner/.", Number: 123},
		"empty owner":     {Repo: "/repo", Number: 123},
		"empty name":      {Repo: "owner/", Number: 123},
		"non-positive pr": {Repo: "owner/repo"},
	} {
		t.Run(name, func(t *testing.T) {
			in := validItemInput(domain.AttentionReadyForFinalReview)
			in.PRReference = &reference
			if _, err := domain.NewAttentionItem(in, nil); err == nil {
				t.Fatal("NewAttentionItem succeeded, want invalid PR reference")
			}
		})
	}
}

func TestNewAttentionItemDetachesInput(t *testing.T) {
	recipe := approvedRecipe
	verifierArt := domain.Artifact{
		ID: "art-good", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:g",
		Provenance: provenance(domain.ProducerVerifier, &recipe),
		Metadata:   runMeta(),
	}
	in := validItemInput(domain.AttentionReadyForFinalReview)
	in.EvidenceSnapshot = []domain.Artifact{verifierArt}
	item, err := domain.NewAttentionItem(in, approvedRecipes())
	if err != nil {
		t.Fatal(err)
	}

	in.EvidenceSnapshot[0] = domain.Artifact{ID: "art-bad", Type: domain.ArtifactKindImage, Digest: "sha256:b", Provenance: provenance(domain.ProducerAgent, nil), Metadata: runMeta()}
	if item.EvidenceSnapshot[0].Provenance.ProducerClass == domain.ProducerAgent {
		t.Error("mutating the input evidence slice changed the validated item")
	}
	recipe = "sha256:tampered"
	if got := item.EvidenceSnapshot[0].Provenance.VerificationRecipeDigest; got == nil || *got != approvedRecipe {
		t.Errorf("mutating the input recipe pointer changed the item's evidence: %v", got)
	}
	in.PRReference.Repo = "other/repo"
	if item.PRReference.Repo != "owner/repo" {
		t.Errorf("mutating the input PR reference changed the item: %v", item.PRReference)
	}
	in.RequestedDecision[0] = "bogus_action"
	if item.RequestedDecision[0] != domain.ActionStop {
		t.Errorf("mutating the input action slice changed the item: %q", item.RequestedDecision[0])
	}
	if err := item.Validate(); err != nil {
		t.Errorf("item invalidated after input mutation: %v", err)
	}
}

func TestNewAttentionItemRecomputesEvidenceEligibility(t *testing.T) {
	recipe := approvedRecipe
	understated := domain.Artifact{
		ID: "art-1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:g",
		Provenance:      provenance(domain.ProducerVerifier, &recipe),
		PublishEligible: false,
		Metadata:        runMeta(),
	}
	in := validItemInput(domain.AttentionReadyForFinalReview)
	in.EvidenceSnapshot = []domain.Artifact{understated}
	item, err := domain.NewAttentionItem(in, approvedRecipes())
	if err != nil {
		t.Fatal(err)
	}
	if !item.EvidenceSnapshot[0].PublishEligible {
		t.Error("evidence publish_eligible was trusted from input, not recomputed by policy")
	}
}

func TestAgentClaimWireExcludesPublishEligible(t *testing.T) {
	claim := domain.AgentClaim{
		Label: "shot", Artifact: "c1", Digest: "sha256:aaa",
		Provenance: provenance(domain.ProducerAgent, nil),
		Metadata:   claimMeta(domain.EvidenceMediaImagePNG),
	}
	if err := claim.Validate(); err != nil {
		t.Fatalf("fixture must be valid: %v", err)
	}
	b, err := json.Marshal(claim)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "publish_eligible") {
		t.Errorf("marshaled agent claim carries publish_eligible: %s", b)
	}
}

func TestNewAttentionItemDerivesBindingSet(t *testing.T) {
	recipe := approvedRecipe
	ev1 := domain.Artifact{ID: "e1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:zzz", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}
	ev2 := domain.Artifact{ID: "e2", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:zzz", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}
	claim := domain.AgentClaim{Label: "shot", Artifact: "c1", Digest: "sha256:aaa", Provenance: provenance(domain.ProducerAgent, nil), Metadata: claimMeta(domain.EvidenceMediaImagePNG)}
	text := domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: "summary"}
	textMeta := claimMeta(domain.EvidenceMediaTextPlain)
	textMeta.SizeBytes = int64(len(text.Content))
	textClaim := domain.AgentClaim{
		Label: "summary", Artifact: "c2", Digest: text.ComputeDigest(),
		Text: &text, Provenance: provenance(domain.ProducerAgent, nil),
		Metadata: textMeta,
	}
	in := validItemInput(domain.AttentionReadyForFinalReview)
	in.PRHeadSHA = "abc123"
	in.EvidenceSnapshot = []domain.Artifact{ev1, ev2}
	in.AgentClaims = []domain.AgentClaim{claim, textClaim}

	item, err := domain.NewAttentionItem(in, approvedRecipes())
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.Digest{"sha256:aaa", "sha256:zzz", text.ComputeDigest()}
	slices.Sort(want)
	if !slices.Equal(item.ArtifactDigests, want) {
		t.Errorf("ArtifactDigests = %v, want %v", item.ArtifactDigests, want)
	}
}

func TestHeadIndependentEvidenceSurvivesRemediation(t *testing.T) {
	recipe := approvedRecipe
	indepProv := provenance(domain.ProducerVerifier, &recipe)
	indepProv.HeadBinding = domain.HeadIndependent
	indepProv.SourceHeadSHA = ""
	indep := domain.Artifact{ID: "lic", Type: domain.ArtifactKindLicenseScan, Digest: "sha256:lic", Provenance: indepProv, Metadata: runMeta()}

	for _, head := range []string{"head-A", "head-B-remediation"} {
		in := validItemInput(domain.AttentionReadyForFinalReview)
		in.PRHeadSHA = head
		in.EvidenceSnapshot = []domain.Artifact{indep}
		if _, err := domain.NewAttentionItem(in, approvedRecipes()); err != nil {
			t.Fatalf("head-independent evidence rejected under head %q: %v", head, err)
		}
	}

	bound := domain.Artifact{ID: "log", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:log", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}
	in := validItemInput(domain.AttentionReadyForFinalReview)
	in.PRHeadSHA = "head-B-remediation"
	in.EvidenceSnapshot = []domain.Artifact{bound}
	if _, err := domain.NewAttentionItem(in, approvedRecipes()); !errors.Is(err, domain.ErrEvidenceHeadMismatch) {
		t.Fatalf("head-bound evidence under a mismatched head = %v, want ErrEvidenceHeadMismatch", err)
	}
}

func TestNewAttentionItemEmptyBindingIsArray(t *testing.T) {
	item, err := domain.NewAttentionItem(validItemInput(domain.AttentionSystemHealth), nil)
	if err != nil {
		t.Fatal(err)
	}
	if item.ArtifactDigests == nil || len(item.ArtifactDigests) != 0 {
		t.Fatalf("ArtifactDigests = %v, want non-nil empty slice", item.ArtifactDigests)
	}
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"artifact_digests":[]`) {
		t.Errorf("serialized item missing artifact_digests:[] — got %s", body)
	}
}

func TestNewAttentionItemActionless(t *testing.T) {
	for _, typ := range []domain.AttentionType{domain.AttentionBlocked, domain.AttentionSpecApproval} {
		t.Run(string(typ), func(t *testing.T) {
			in := validItemInput(typ)
			in.RequestedDecision = []domain.Action{}
			item, err := domain.NewAttentionItem(in, nil)
			if err != nil {
				t.Fatalf("NewAttentionItem(%s, no actions): %v", typ, err)
			}
			body, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), `"requested_decision":[]`) {
				t.Errorf("serialized item missing requested_decision:[] — got %s", body)
			}
		})
	}
	in := validItemInput(domain.AttentionBlocked)
	in.RequestedDecision = nil
	if _, err := domain.NewAttentionItem(in, nil); err != nil {
		t.Fatalf("NewAttentionItem(blocked, nil actions): %v", err)
	}
}

func TestRetiredBlockedItemIsValidOnlyClosed(t *testing.T) {
	for _, status := range domain.AllItemStatuses {
		t.Run(string(status), func(t *testing.T) {
			in := validItemInput(domain.AttentionBlocked)
			in.Status = status
			item, err := domain.NewAttentionItem(in, nil)
			if status == domain.StatusOpen {
				if !errors.Is(err, domain.ErrRetiredItemTypeOpen) {
					t.Fatalf("NewAttentionItem(open blocked) = %v, want ErrRetiredItemTypeOpen", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewAttentionItem(%s blocked): %v", status, err)
			}
			item.Status = domain.StatusOpen
			if err := item.Validate(); !errors.Is(err, domain.ErrRetiredItemTypeOpen) {
				t.Fatalf("Validate(reopened blocked) = %v, want ErrRetiredItemTypeOpen", err)
			}
		})
	}
}

func TestValidateRejectsBindingMismatch(t *testing.T) {
	base := func() domain.AttentionItem {
		recipe := approvedRecipe
		in := validItemInput(domain.AttentionReadyForFinalReview)
		in.PRHeadSHA = "abc123"
		in.EvidenceSnapshot = []domain.Artifact{{ID: "e1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:log", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}}
		item, err := domain.NewAttentionItem(in, approvedRecipes())
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	for _, tc := range []struct {
		name    string
		digests []domain.Digest
	}{
		{"extra unrendered digest", []domain.Digest{"sha256:log", "sha256:phantom"}},
		{"omitted rendered digest", nil},
		{"substituted digest", []domain.Digest{"sha256:other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := base()
			item.ArtifactDigests = tc.digests
			if err := item.Validate(); !errors.Is(err, domain.ErrBindingMismatch) {
				t.Fatalf("Validate() = %v, want ErrBindingMismatch", err)
			}
		})
	}
}

func TestValidateRejectsCorruptTiming(t *testing.T) {
	item, err := domain.NewAttentionItem(validItemInput(domain.AttentionSpecApproval), nil)
	if err != nil {
		t.Fatal(err)
	}
	item.Timing = domain.TimingSummary{DeliveryCount: -1}
	if err := item.Validate(); !errors.Is(err, domain.ErrInconsistentTiming) {
		t.Fatalf("Validate() = %v, want ErrInconsistentTiming", err)
	}
}

func TestValidateRejectsInvalidationWithoutSupersession(t *testing.T) {
	recipe := approvedRecipe
	readyItem := func() domain.AttentionItem {
		in := validItemInput(domain.AttentionReadyForFinalReview)
		in.PRHeadSHA = "abc123"
		in.EvidenceSnapshot = []domain.Artifact{{ID: "e1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:log", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}}
		item, err := domain.NewAttentionItem(in, approvedRecipes())
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	fact := &domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged,
		Bound:  "abc123", Observed: "def456",
		ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}

	openItem := readyItem()
	openItem.ReadinessInvalidation = fact
	if err := openItem.Validate(); !errors.Is(err, domain.ErrReadinessInvalidationNotSuperseded) {
		t.Fatalf("open ready item Validate() = %v, want ErrReadinessInvalidationNotSuperseded", err)
	}

	superseded := readyItem()
	superseded.ReadinessInvalidation = fact
	superseded.Status = domain.StatusSuperseded
	if err := superseded.Validate(); err != nil {
		t.Fatalf("superseded ready item Validate() = %v, want nil", err)
	}

	identityChanged := readyItem()
	identityChanged.ReadinessInvalidation = &domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationIdentityChanged,
		Bound:  "84958515#450", Observed: "84958516#451",
		ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	identityChanged.Status = domain.StatusSuperseded
	if err := identityChanged.Validate(); err != nil {
		t.Fatalf("identity-changed ready item Validate() = %v, want nil", err)
	}

	wrongType, err := domain.NewAttentionItem(validItemInput(domain.AttentionSpecApproval), nil)
	if err != nil {
		t.Fatal(err)
	}
	wrongType.ReadinessInvalidation = fact
	wrongType.Status = domain.StatusSuperseded
	if err := wrongType.Validate(); !errors.Is(err, domain.ErrReadinessInvalidationOutsideReview) {
		t.Fatalf("non-review item Validate() = %v, want ErrReadinessInvalidationOutsideReview", err)
	}
}

func TestWithDecidedAt(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	base, err := domain.NewAttentionItem(validItemInput(domain.AttentionSpecApproval), nil)
	if err != nil {
		t.Fatal(err)
	}
	if base.DecidedAt != nil {
		t.Fatalf("constructor set decided_at %v, want nil", base.DecidedAt)
	}

	decided, err := base.WithDecidedAt(ts)
	if err != nil {
		t.Fatalf("WithDecidedAt: %v", err)
	}
	if decided.DecidedAt == nil || !decided.DecidedAt.Equal(ts) {
		t.Fatalf("decided_at = %v, want %v", decided.DecidedAt, ts)
	}
	if err := decided.Validate(); err != nil {
		t.Fatalf("stamped item Validate: %v", err)
	}
	if base.DecidedAt != nil {
		t.Fatal("WithDecidedAt mutated its receiver")
	}

	if _, err := base.WithDecidedAt(time.Time{}); !errors.Is(err, domain.ErrMissingTimestamp) {
		t.Fatalf("zero instant = %v, want ErrMissingTimestamp", err)
	}
	if _, err := base.WithDecidedAt(ts.In(time.FixedZone("PST", -8*3600))); !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("non-UTC instant = %v, want ErrTimestampNotUTC", err)
	}
	if _, err := decided.WithDecidedAt(ts.Add(time.Hour)); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("re-stamp = %v, want ErrImmutableTransition", err)
	}
}

func TestValidateDecidedAt(t *testing.T) {
	base, err := domain.NewAttentionItem(validItemInput(domain.AttentionSpecApproval), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("zero", func(t *testing.T) {
		item := base
		item.DecidedAt = &time.Time{}
		if err := item.Validate(); !errors.Is(err, domain.ErrMissingTimestamp) {
			t.Fatalf("Validate() = %v, want ErrMissingTimestamp", err)
		}
	})
	t.Run("non-UTC", func(t *testing.T) {
		item := base
		local := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("PST", -8*3600))
		item.DecidedAt = &local
		if err := item.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
			t.Fatalf("Validate() = %v, want ErrTimestampNotUTC", err)
		}
	})
}

func TestCreatedAtContract(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	in := validItemInput(domain.AttentionSpecApproval)
	in.CreatedAt = &ts
	item, err := domain.NewAttentionItem(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts = ts.Add(time.Hour)
	want := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if item.CreatedAt == nil || !item.CreatedAt.Equal(want) {
		t.Fatalf("created_at = %v, want %v", item.CreatedAt, want)
	}

	t.Run("legacy nil", func(t *testing.T) {
		legacy, err := domain.NewAttentionItem(validItemInput(domain.AttentionSpecApproval), nil)
		if err != nil {
			t.Fatal(err)
		}
		if legacy.CreatedAt != nil {
			t.Fatalf("created_at = %v, want nil", legacy.CreatedAt)
		}
	})
	t.Run("zero", func(t *testing.T) {
		invalid := item
		invalid.CreatedAt = &time.Time{}
		if err := invalid.Validate(); !errors.Is(err, domain.ErrMissingTimestamp) {
			t.Fatalf("Validate() = %v, want ErrMissingTimestamp", err)
		}
	})
	t.Run("non-UTC", func(t *testing.T) {
		invalid := item
		local := want.In(time.FixedZone("PST", -8*60*60))
		invalid.CreatedAt = &local
		if err := invalid.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
			t.Fatalf("Validate() = %v, want ErrTimestampNotUTC", err)
		}
	})
}

func TestValidateExpiresWhen(t *testing.T) {
	base, err := domain.NewAttentionItem(validItemInput(domain.AttentionSpecApproval), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("zero", func(t *testing.T) {
		item := base
		item.ExpiresWhen = &time.Time{}
		if err := item.Validate(); !errors.Is(err, domain.ErrMissingTimestamp) {
			t.Fatalf("Validate() = %v, want ErrMissingTimestamp", err)
		}
	})
	t.Run("non-UTC", func(t *testing.T) {
		item := base
		local := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("PST", -8*3600))
		item.ExpiresWhen = &local
		if err := item.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
			t.Fatalf("Validate() = %v, want ErrTimestampNotUTC", err)
		}
	})
}

func TestNewAttentionItemNormalizesExpiresWhen(t *testing.T) {
	in := validItemInput(domain.AttentionSpecApproval)
	local := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("CEST", 2*60*60))
	in.ExpiresWhen = &local
	item, err := domain.NewAttentionItem(in, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem with a non-UTC expires_when: %v", err)
	}
	if item.ExpiresWhen == nil {
		t.Fatal("expires_when is nil, want the normalized instant")
	}
	if item.ExpiresWhen.Location() != time.UTC {
		t.Errorf("expires_when location = %v, want UTC", item.ExpiresWhen.Location())
	}
	if !item.ExpiresWhen.Equal(local) {
		t.Errorf("expires_when = %v, want the same instant as %v", item.ExpiresWhen, local)
	}
}

func TestAttentionItemCommitPlanNotice(t *testing.T) {
	for _, reason := range domain.AllCommitPlanNoticeReasons {
		t.Run(string(reason), func(t *testing.T) {
			in := validItemInput(domain.AttentionReadyForFinalReview)
			r := reason
			in.CommitPlanNotice = &r
			item, err := domain.NewAttentionItem(in, nil)
			if err != nil {
				t.Fatalf("NewAttentionItem: %v", err)
			}
			body, err := json.Marshal(item)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var decoded domain.AttentionItem
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if err := decoded.Validate(); err != nil {
				t.Fatalf("decoded item rejected: %v", err)
			}
			if decoded.CommitPlanNotice == nil || *decoded.CommitPlanNotice != reason {
				t.Fatalf("round trip lost the notice: %v", decoded.CommitPlanNotice)
			}
		})
	}
}

func TestNewAttentionItemRejects(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*domain.AttentionItemInput)
		wantErr error
	}{
		{
			name:    "unknown type",
			mutate:  func(in *domain.AttentionItemInput) { in.Type = "not_a_type" },
			wantErr: domain.ErrUnknownAttentionType,
		},
		{
			name:    "invalid subject type",
			mutate:  func(in *domain.AttentionItemInput) { in.Subject.Type = "planet" },
			wantErr: domain.ErrInvalidSubjectType,
		},
		{
			name:    "missing project_id",
			mutate:  func(in *domain.AttentionItemInput) { in.ProjectID = "" },
			wantErr: domain.ErrEmptyID,
		},
		{
			name: "invalid commit plan notice",
			mutate: func(in *domain.AttentionItemInput) {
				bad := domain.CommitPlanNoticeReason("plan_rejected")
				in.CommitPlanNotice = &bad
			},
			wantErr: domain.ErrInvalidCommitPlanNotice,
		},
		{
			name: "agent claim without metadata",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = []domain.AgentClaim{{
					Label: "shot", Artifact: "art-1", Digest: "sha256:s", Provenance: provenance(domain.ProducerAgent, nil),
				}}
			},
			wantErr: domain.ErrInvalidEvidenceMediaType,
		},
		{
			name: "agent claim on the run evidence channel",
			mutate: func(in *domain.AttentionItemInput) {
				meta := claimMeta(domain.EvidenceMediaImagePNG)
				meta.Source = domain.EvidenceSourceRun
				in.AgentClaims = []domain.AgentClaim{{
					Label: "shot", Artifact: "art-1", Digest: "sha256:s", Provenance: provenance(domain.ProducerAgent, nil),
					Metadata: meta,
				}}
			},
			wantErr: domain.ErrEvidenceSourceMismatch,
		},
		{
			name: "text claim whose metadata names another media type",
			mutate: func(in *domain.AttentionItemInput) {
				claims := textClaims(domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: "shown text"}, "")
				claims[0].Metadata.MediaType = domain.EvidenceMediaTextMarkdown
				in.AgentClaims = claims
			},
			wantErr: domain.ErrClaimTextMediaTypeMismatch,
		},
		{
			name: "agent claim without label",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = []domain.AgentClaim{{Artifact: "art-1", Metadata: claimMeta(domain.EvidenceMediaImagePNG)}}
			},
			wantErr: domain.ErrEmptyField,
		},
		{
			name: "agent claim without artifact",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = []domain.AgentClaim{{Label: "note", Metadata: claimMeta(domain.EvidenceMediaImagePNG)}}
			},
			wantErr: domain.ErrEmptyID,
		},
		{
			name: "agent claim without digest",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = []domain.AgentClaim{{Label: "shot", Artifact: "art-1", Metadata: claimMeta(domain.EvidenceMediaImagePNG)}}
			},
			wantErr: domain.ErrEmptyField,
		},
		{
			name: "agent claim without provenance",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = []domain.AgentClaim{{Label: "shot", Artifact: "art-1", Digest: "sha256:s", Metadata: claimMeta(domain.EvidenceMediaImagePNG)}}
			},
			wantErr: domain.ErrInvalidProducerClass,
		},
		{
			name: "agent claim with verifier provenance",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = []domain.AgentClaim{{
					Label: "shot", Artifact: "art-1", Digest: "sha256:s",
					Provenance: provenance(domain.ProducerVerifier, nil),
					Metadata:   claimMeta(domain.EvidenceMediaImagePNG),
				}}
			},
			wantErr: domain.ErrNonAgentClaim,
		},
		{
			name: "agent claim with daemon provenance",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = []domain.AgentClaim{{
					Label: "shot", Artifact: "art-1", Digest: "sha256:s",
					Provenance: provenance(domain.ProducerDaemon, nil),
					Metadata:   claimMeta(domain.EvidenceMediaImagePNG),
				}}
			},
			wantErr: domain.ErrNonAgentClaim,
		},
		{
			name: "high-sensitivity text claim",
			mutate: func(in *domain.AttentionItemInput) {
				claims := textClaims(domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: "secret"}, "")
				claims[0].Provenance.SensitivityClass = domain.SensitivityHigh
				in.AgentClaims = claims
			},
			wantErr: domain.ErrHighSensitivityClaimText,
		},
		{
			name: "text claim with unregistered media type",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = textClaims(domain.ClaimText{MediaType: "text/html", Content: "x"}, "")
			},
			wantErr: domain.ErrInvalidClaimMediaType,
		},
		{
			name: "text claim with empty content",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = textClaims(domain.ClaimText{MediaType: domain.MediaTypeTextPlain}, "")
			},
			wantErr: domain.ErrEmptyField,
		},
		{
			name: "text claim with invalid UTF-8 content",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = textClaims(domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: "\xff"}, "")
			},
			wantErr: domain.ErrClaimTextNotUTF8,
		},
		{
			name: "text claim over the size cap",
			mutate: func(in *domain.AttentionItemInput) {
				oversize := strings.Repeat("a", domain.MaxClaimTextBytes+1)
				in.AgentClaims = textClaims(domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: oversize}, "")
			},
			wantErr: domain.ErrClaimTextTooLarge,
		},
		{
			name: "text claim digest not over its content",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = textClaims(domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: "shown text"}, "sha256:other")
			},
			wantErr: domain.ErrClaimTextDigestMismatch,
		},
		{
			name: "text claim size not equal to its content",
			mutate: func(in *domain.AttentionItemInput) {
				claims := textClaims(domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: "shown text"}, "")
				claims[0].Metadata.SizeBytes++
				in.AgentClaims = claims
			},
			wantErr: domain.ErrClaimTextSizeMismatch,
		},
		{
			name:    "non-positive item_version",
			mutate:  func(in *domain.AttentionItemInput) { in.ItemVersion = 0 },
			wantErr: domain.ErrNonPositive,
		},
		{
			name: "run_id on a system subject",
			mutate: func(in *domain.AttentionItemInput) {
				runID := domain.RunID("run-1")
				in.Subject = domain.Subject{Type: domain.SubjectSystem, ID: "sys", RunID: &runID}
			},
			wantErr: domain.ErrSubjectRunIDMismatch,
		},
		{
			name: "duplicate evidence artifact",
			mutate: func(in *domain.AttentionItemInput) {
				recipe := approvedRecipe
				a := domain.Artifact{ID: "dup", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:d", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}
				in.EvidenceSnapshot = []domain.Artifact{a, a}
			},
			wantErr: domain.ErrDuplicate,
		},
		{
			name: "empty run_id pointer",
			mutate: func(in *domain.AttentionItemInput) {
				empty := domain.RunID("")
				in.Subject.RunID = &empty
			},
			wantErr: domain.ErrEmptyID,
		},
		{
			name: "empty conversation_id pointer",
			mutate: func(in *domain.AttentionItemInput) {
				empty := domain.ConversationID("")
				in.ConversationID = &empty
			},
			wantErr: domain.ErrEmptyID,
		},
		{
			name: "zero expires_when",
			mutate: func(in *domain.AttentionItemInput) {
				var zero time.Time
				in.ExpiresWhen = &zero
			},
			wantErr: domain.ErrMissingTimestamp,
		},
		{
			name: "evidence head mismatch",
			mutate: func(in *domain.AttentionItemInput) {
				recipe := approvedRecipe
				in.PRHeadSHA = "head-A"
				in.EvidenceSnapshot = []domain.Artifact{{ID: "e1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:e", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}}
			},
			wantErr: domain.ErrEvidenceHeadMismatch,
		},
		{
			name: "claim reuses evidence id",
			mutate: func(in *domain.AttentionItemInput) {
				recipe := approvedRecipe
				in.PRHeadSHA = "abc123"
				in.EvidenceSnapshot = []domain.Artifact{{ID: "shared", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:e", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}}
				in.AgentClaims = []domain.AgentClaim{{Label: "x", Artifact: "shared", Digest: "sha256:c", Provenance: provenance(domain.ProducerAgent, nil), Metadata: claimMeta(domain.EvidenceMediaImagePNG)}}
			},
			wantErr: domain.ErrArtifactIdentityConflict,
		},
		{
			name: "claim id maps to two digests",
			mutate: func(in *domain.AttentionItemInput) {
				in.AgentClaims = []domain.AgentClaim{
					{Label: "a", Artifact: "c1", Digest: "sha256:x", Provenance: provenance(domain.ProducerAgent, nil), Metadata: claimMeta(domain.EvidenceMediaImagePNG)},
					{Label: "b", Artifact: "c1", Digest: "sha256:y", Provenance: provenance(domain.ProducerAgent, nil), Metadata: claimMeta(domain.EvidenceMediaImagePNG)},
				}
			},
			wantErr: domain.ErrArtifactIdentityConflict,
		},
		{
			name:    "invalid priority",
			mutate:  func(in *domain.AttentionItemInput) { in.Priority = "screaming" },
			wantErr: domain.ErrInvalidPriority,
		},
		{
			name:    "invalid status",
			mutate:  func(in *domain.AttentionItemInput) { in.Status = "vanished" },
			wantErr: domain.ErrInvalidItemStatus,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validItemInput(domain.AttentionSpecApproval)
			tt.mutate(&in)
			_, err := domain.NewAttentionItem(in, nil)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestBlockingSupersessionValidate(t *testing.T) {
	cases := []struct {
		name    string
		cond    domain.BlockingSupersession
		wantErr error
	}{
		{
			"valid waiver condition",
			domain.BlockingSupersession{Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 42},
			nil,
		},
		{
			"zero kind",
			domain.BlockingSupersession{RepositoryID: 42},
			domain.ErrInvalidSupersessionKind,
		},
		{
			"unknown kind",
			domain.BlockingSupersession{Kind: "operator_snooze", RepositoryID: 42},
			domain.ErrInvalidSupersessionKind,
		},
		{
			"non-positive repository",
			domain.BlockingSupersession{Kind: domain.SupersessionBackupEncryptionWaiver},
			domain.ErrNonPositive,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cond.Validate()
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestBlockingSupersessionSupersedes(t *testing.T) {
	cond := domain.BlockingSupersession{
		Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 42,
	}
	configure := func(id int64) domain.AdmissionPolicy {
		return domain.AdmissionPolicy{BackupEncryptionWaiverRepositoryID: &id}
	}

	if err := cond.Supersedes(configure(42)); err != nil {
		t.Fatalf("configured waiver: %v", err)
	}
	if err := cond.Supersedes(domain.AdmissionPolicy{}); !errors.Is(err, domain.ErrWaiverNotConfigured) {
		t.Fatalf("cleared waiver = %v, want %v", err, domain.ErrWaiverNotConfigured)
	}
	if err := cond.Supersedes(configure(7)); !errors.Is(err, domain.ErrWaiverNotConfigured) {
		t.Fatalf("retargeted waiver = %v, want %v", err, domain.ErrWaiverNotConfigured)
	}
	healthy := healthyBackupHealth()
	if err := cond.Supersedes(domain.AdmissionPolicy{BackupHealth: &healthy}); err != nil {
		t.Fatalf("healthy encrypted backup did not supersede legacy waiver notice: %v", err)
	}
	unhealthy := healthyBackupHealth()
	unhealthy.Encryption = domain.BackupHealthUnhealthy
	waived := configure(42)
	waived.BackupHealth = &unhealthy
	if err := cond.Supersedes(waived); !errors.Is(err, domain.ErrCheckpointNotEncrypted) {
		t.Fatalf("unhealthy encrypted backup under a configured waiver = %v, want %v", err, domain.ErrCheckpointNotEncrypted)
	}
	malformed := domain.BlockingSupersession{Kind: "operator_snooze", RepositoryID: 42}
	if err := malformed.Supersedes(configure(42)); !errors.Is(err, domain.ErrInvalidSupersessionKind) {
		t.Fatalf("malformed condition = %v, want %v", err, domain.ErrInvalidSupersessionKind)
	}
}

func TestAttentionItemBlockingSupersessionRules(t *testing.T) {
	cond := domain.BlockingSupersession{
		Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 42,
	}

	in := validItemInput(domain.AttentionSystemHealth)
	in.BlockingSupersession = &cond
	item, err := domain.NewAttentionItem(in, nil)
	if err != nil {
		t.Fatalf("system_health with condition: %v", err)
	}
	cond.RepositoryID = 7
	if item.BlockingSupersession.RepositoryID != 42 {
		t.Fatalf("constructed item aliases caller condition: repository %d", item.BlockingSupersession.RepositoryID)
	}

	wrongType := validItemInput(domain.AttentionSpecApproval)
	wrongType.BlockingSupersession = &domain.BlockingSupersession{
		Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 42,
	}
	if _, err := domain.NewAttentionItem(wrongType, nil); !errors.Is(err, domain.ErrSupersessionOutsideSystemHealth) {
		t.Fatalf("non-system_health = %v, want %v", err, domain.ErrSupersessionOutsideSystemHealth)
	}

	malformed := validItemInput(domain.AttentionSystemHealth)
	malformed.BlockingSupersession = &domain.BlockingSupersession{
		Kind: domain.SupersessionBackupEncryptionWaiver,
	}
	if _, err := domain.NewAttentionItem(malformed, nil); !errors.Is(err, domain.ErrNonPositive) {
		t.Fatalf("malformed payload = %v, want %v", err, domain.ErrNonPositive)
	}
}

func TestAttentionItemHealthPostureRules(t *testing.T) {
	t.Run("missing on system health", func(t *testing.T) {
		in := validItemInput(domain.AttentionSystemHealth)
		in.Posture = nil
		if _, err := domain.NewAttentionItem(in, nil); !errors.Is(err, domain.ErrHealthPostureInconsistent) {
			t.Fatalf("missing posture = %v, want %v", err, domain.ErrHealthPostureInconsistent)
		}
	})

	t.Run("present on another type", func(t *testing.T) {
		in := validItemInput(domain.AttentionSpecApproval)
		posture := domain.HealthPostureBlocking
		in.Posture = &posture
		if _, err := domain.NewAttentionItem(in, nil); !errors.Is(err, domain.ErrHealthPostureInconsistent) {
			t.Fatalf("foreign posture = %v, want %v", err, domain.ErrHealthPostureInconsistent)
		}
	})

	t.Run("unknown posture", func(t *testing.T) {
		in := validItemInput(domain.AttentionSystemHealth)
		posture := domain.HealthPosture("informational")
		in.Posture = &posture
		if _, err := domain.NewAttentionItem(in, nil); !errors.Is(err, domain.ErrInvalidHealthPosture) {
			t.Fatalf("unknown posture = %v, want %v", err, domain.ErrInvalidHealthPosture)
		}
	})

	t.Run("advisory with supersession", func(t *testing.T) {
		in := validItemInput(domain.AttentionSystemHealth)
		posture := domain.HealthPostureAdvisory
		in.Posture = &posture
		in.BlockingSupersession = &domain.BlockingSupersession{
			Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 42,
		}
		if _, err := domain.NewAttentionItem(in, nil); !errors.Is(err, domain.ErrSupersessionOnAdvisoryHealth) {
			t.Fatalf("advisory supersession = %v, want %v", err, domain.ErrSupersessionOnAdvisoryHealth)
		}
	})

	t.Run("constructor detaches posture", func(t *testing.T) {
		in := validItemInput(domain.AttentionSystemHealth)
		item, err := domain.NewAttentionItem(in, nil)
		if err != nil {
			t.Fatal(err)
		}
		*in.Posture = domain.HealthPostureAdvisory
		if *item.Posture != domain.HealthPostureBlocking {
			t.Fatalf("constructed posture = %q, want blocking", *item.Posture)
		}
	})
}

func validDecisions() []domain.Decision {
	return []domain.Decision{{
		Question:    "Which retention period applies to exported logs?",
		WhyBlocking: "The specification cannot fix the schema without it.",
		Options: []domain.DecisionOption{
			{Label: "30 days", Tradeoffs: "Cheaper storage, shorter audit window."},
			{Label: "1 year", Tradeoffs: "Longer audit window, higher storage cost."},
		},
		Recommendation: "30 days",
	}}
}

func agentQuestionClaim(facts *domain.AgentQuestionFacts) domain.AgentClaim {
	digest, err := facts.ComputeDigest()
	if err != nil {
		panic(err)
	}
	prov := provenance(domain.ProducerAgent, nil)
	prov.ProducerInvocationID = facts.InvocationID
	prov.HeadBinding = domain.HeadIndependent
	prov.SourceHeadSHA = ""
	return domain.AgentClaim{
		Label: domain.AgentQuestionClaimLabel, Artifact: "decisions-" + domain.ArtifactID(facts.InvocationID),
		Digest: digest, Provenance: prov,
		Metadata: claimMeta(domain.EvidenceMediaApplicationJSON),
	}
}

func TestValidateSurfaceFirstOpenedAt(t *testing.T) {
	base, err := domain.NewAttentionItem(validItemInput(domain.AttentionSpecApproval), nil)
	if err != nil {
		t.Fatal(err)
	}
	if base.SurfaceFirstOpenedAt != nil {
		t.Fatalf("constructor set surface_first_opened_at %v, want nil", base.SurfaceFirstOpenedAt)
	}
	opened := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name string
		at   time.Time
		want error
	}{
		{"utc", opened, nil},
		{"zero", time.Time{}, domain.ErrMissingTimestamp},
		{"non-UTC", opened.In(time.FixedZone("PST", -8*3600)), domain.ErrTimestampNotUTC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := base
			at := tc.at
			item.SurfaceFirstOpenedAt = &at
			if err := item.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestProductionFindingAdjudicationItemIDKeepsTheRoundIdentityAtRevisionOne(t *testing.T) {
	if got := domain.ProductionFindingAdjudicationItemID("run-1", 2, 1); got != "production-review-run-1-2" {
		t.Fatalf("revision 1 id = %q", got)
	}
	if got := domain.ProductionFindingAdjudicationItemID("run-1", 2, 2); got != "production-review-run-1-2-revision-2" {
		t.Fatalf("revision 2 id = %q", got)
	}
}

func TestClaimTextDigestIsTheContentAddressOfItsBytes(t *testing.T) {
	got := domain.ClaimText{MediaType: domain.MediaTypeTextMarkdown, Content: "abc"}.ComputeDigest()
	if got != "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("digest = %q", got)
	}
}

func TestReadinessInvalidationValidate(t *testing.T) {
	valid := domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: "head-1", Observed: "head-2",
		ObservedAt: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC),
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("divergent fact: %v", err)
	}
	for name, tc := range map[string]struct {
		mutate func(*domain.ReadinessInvalidation)
		want   error
	}{
		"observed equals bound": {func(r *domain.ReadinessInvalidation) { r.Observed = r.Bound }, domain.ErrReadinessInvalidationNotDivergent},
		"no observation time":   {func(r *domain.ReadinessInvalidation) { r.ObservedAt = time.Time{} }, domain.ErrMissingTimestamp},
		"observed off UTC": {func(r *domain.ReadinessInvalidation) {
			r.ObservedAt = r.ObservedAt.In(time.FixedZone("CST", -6*60*60))
		}, domain.ErrTimestampNotUTC},
	} {
		t.Run(name, func(t *testing.T) {
			got := valid
			tc.mutate(&got)
			if err := got.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestNewAttentionItemDetachesSubjectClaimsAndConversation(t *testing.T) {
	in := validItemInput(domain.AttentionSpecApproval)
	runID, conversation := domain.RunID("run-1"), domain.ConversationID("conversation-1")
	in.Subject.RunID = &runID
	in.ConversationID = &conversation
	in.AgentClaims = textClaims(domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: "shown text"}, "")
	item := mustItem(t, in)
	runID, conversation = "run-other", "conversation-other"
	in.AgentClaims[0].Label = "mutated"
	in.AgentClaims[0].Text.Content = "mutated"
	if *item.Subject.RunID != "run-1" || *item.ConversationID != "conversation-1" {
		t.Fatalf("item shares its caller's pointers: run %q conversation %q", *item.Subject.RunID, *item.ConversationID)
	}
	if claim := item.AgentClaims[0]; claim.Label != "summary" || claim.Text.Content != "shown text" {
		t.Fatalf("item shares its caller's claim: %+v", claim)
	}

	task := validItemInput(domain.AttentionSpecApproval)
	taskID := domain.TaskID("task-1")
	task.Subject = domain.Subject{Type: domain.SubjectTask, ID: "task-1", TaskID: &taskID}
	taskItem := mustItem(t, task)
	taskID = "task-other"
	if *taskItem.Subject.TaskID != "task-1" {
		t.Fatalf("item shares its caller's task id: %q", *taskItem.Subject.TaskID)
	}
}

func TestClaimsMayShareAnArtifactAndDigestUnderTwoLabels(t *testing.T) {
	in := validItemInput(domain.AttentionSpecApproval)
	shot := domain.AgentClaim{
		Label: "before", Artifact: "art-1", Digest: "sha256:s",
		Provenance: provenance(domain.ProducerAgent, nil), Metadata: claimMeta(domain.EvidenceMediaImagePNG),
	}
	again := shot
	again.Label = "after"
	in.AgentClaims = []domain.AgentClaim{shot, again}
	item := mustItem(t, in)
	if !slices.Equal(item.ArtifactDigests, []domain.Digest{"sha256:s"}) {
		t.Fatalf("artifact_digests = %v, want the shared digest once", item.ArtifactDigests)
	}
}

func TestAttentionItemFromALegacyNullBindingSetValidates(t *testing.T) {
	item := mustItem(t, validItemInput(domain.AttentionSystemHealth))
	item.ArtifactDigests = nil
	if err := item.Validate(); err != nil {
		t.Fatalf("legacy null artifact_digests = %v, want accepted", err)
	}
}

func TestAttentionItemOffersOnlyItsRequestedDecisions(t *testing.T) {
	item := mustItem(t, validItemInput(domain.AttentionSpecApproval))
	if !item.Offers(domain.ActionStop) {
		t.Fatal("item does not offer its requested decision")
	}
	if item.Offers(domain.ActionApprove) {
		t.Fatal("item offers a valid action it did not request")
	}
}

func TestCanonicalizeStoredRowRewritesExpiresWhenToTheSameUTCInstant(t *testing.T) {
	fresh := mustItem(t, validItemInput(domain.AttentionSpecApproval))
	expires := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	fresh.ExpiresWhen = &expires
	stored := fresh
	local := expires.In(time.FixedZone("CET", 60*60))
	stored.ExpiresWhen = &local
	stored.CanonicalizeStoredRow()
	if err := stored.Validate(); err != nil {
		t.Fatalf("canonicalized row = %v", err)
	}
	want, err := json.Marshal(fresh)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("canonicalized row encodes as\n%s\nwant\n%s", got, want)
	}
}
