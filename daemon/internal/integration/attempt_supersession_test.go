package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	attemptSweepProject domain.ProjectID = "project-attempt-sweep"
	attemptSweepRunID   domain.RunID     = "run-implementation-attempt-sweep"
)

const reattemptReason = "operator reattempt after a transient failure"

func expectedSupersessionSuffix(attemptNumber int, reason string) string {
	return fmt.Sprintf(
		" Superseded by attempt %d of this campaign (reattempt reason: %s); no recovery choice is needed.",
		attemptNumber, reason,
	)
}

func productionFailureCardID(runID domain.RunID) domain.ItemID {
	return domain.ItemID("execution-failure-" + string(productionInvocationForRun(runID)))
}

func driveApprovedCampaign(t *testing.T, f *workflowFixture, additionalKeys ...domain.PolicyKey) (domain.CampaignID, domain.RunID) {
	t.Helper()
	campaignID, specificationRunID, approval := driveCampaignToApproval(t, f, additionalKeys...)
	if _, err := f.signet.Submit(context.Background(), signet.ClientCommand{
		CommandID: "approve-attempt-sweep", DeviceID: deviceA,
		ExpectedEntityVersion: approval.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: approval.Item.ID, Action: domain.ActionApprove,
			ItemVersion: approval.Item.ItemVersion, ArtifactDigests: approval.Item.ArtifactDigests,
		},
	}); err != nil {
		t.Fatalf("approve specification: %v", err)
	}
	return campaignID, specificationRunID
}

func driveCampaignToApproval(t *testing.T, f *workflowFixture, additionalKeys ...domain.PolicyKey) (domain.CampaignID, domain.RunID, signet.AttentionItemSnapshot) {
	t.Helper()
	campaignID, specificationRunID := submitCampaignSpecification(t, f, additionalKeys...)
	reconcileCapabilityRetryPass(t, f, "specification")
	approval, err := f.signet.GetAttentionItem(context.Background(),
		domain.ItemID("spec-approval-"+string(attemptSweepRunID)+"-1"))
	if err != nil {
		t.Fatalf("get specification approval: %v", err)
	}
	return campaignID, specificationRunID, approval
}

func submitCampaignSpecification(t *testing.T, f *workflowFixture, additionalKeys ...domain.PolicyKey) (domain.CampaignID, domain.RunID) {
	t.Helper()
	ctx := context.Background()
	f.seedDevices(t)
	manifest := capabilityRetryManifest(t)

	specificationRunID, err := engine.SpecificationRunIDForImplementation(attemptSweepRunID)
	if err != nil {
		t.Fatalf("derive specification run: %v", err)
	}
	campaignID, err := engine.ProductionCampaignIDForImplementation(attemptSweepRunID)
	if err != nil {
		t.Fatalf("derive campaign: %v", err)
	}
	source, policyArtifact, resolved := registerSubmissionArtifactsWithPolicyKeys(
		t, f.store, string(specificationRunID), append(capabilityRetryPolicy(t, manifest, specificationRunID), additionalKeys...))
	policyBody, err := json.Marshal(resolved.Keys)
	if err != nil {
		t.Fatalf("marshal policy keys: %v", err)
	}
	for _, input := range []struct {
		digest domain.Digest
		body   []byte
	}{
		{source.Digest, submissionSpecification(string(specificationRunID))},
		{policyArtifact.Digest, policyBody},
		{capabilityRetrySpecificationPrompt, capabilityRetrySpecificationPromptBody},
	} {
		if _, err := f.blobs.Put(input.digest, bytes.NewReader(input.body)); err != nil {
			t.Fatalf("put blob %s: %v", input.digest, err)
		}
	}
	specificationInvocation := domain.InvocationID(engine.SpecificationDispatchMarkerKey(specificationRunID))
	if err := specifyfake.Script(f.driver, specificationInvocation, 0, 0, specify.Output{
		Specification: &specify.Specification{
			Summary:    "The implementation plan is ready.",
			Body:       "# Approved Specification\n\nRun the implementation stage.",
			Addressals: []specify.Addressal{},
		},
	}); err != nil {
		t.Fatalf("script specification: %v", err)
	}
	publicationBytes, err := json.Marshal(productionPublicationMetadata())
	if err != nil {
		t.Fatalf("marshal publication: %v", err)
	}
	if _, err := engine.SubmitSpecificationRun(ctx, f.store, engine.SpecificationRunSpec{
		SpecificationRunID: specificationRunID, ImplementationRunID: attemptSweepRunID,
		ProjectID: attemptSweepProject, SourceArtifactID: source.ID,
		PolicyArtifactID: policyArtifact.ID, ResolvedPolicy: resolved,
		Publication:       productionPublicationMetadata(),
		PublicationDigest: domain.Digest(contentaddr.Sum(publicationBytes)),
		PublicationBytes:  publicationBytes,
		CampaignID:        campaignID, AttemptNumber: 1,
	}); err != nil {
		t.Fatalf("submit specification run: %v", err)
	}
	return campaignID, specificationRunID
}

func driveRunToFailureCard(t *testing.T, f *workflowFixture, runID domain.RunID) domain.ItemID {
	t.Helper()
	ctx := context.Background()
	f.driver.Script(productionInvocationForRun(runID), fake.StageScript{
		Outcome: fake.OutcomeFail,
		Result:  exec.StageResult{Summary: "The stage ended without an accepted result."},
	})
	cardID := productionFailureCardID(runID)
	for pass := 0; pass < 6; pass++ {
		reconcileCapabilityRetryPass(t, f, fmt.Sprintf("drive %s failure pass %d", runID, pass))
		card, err := f.signet.GetAttentionItem(ctx, cardID)
		if err == nil && card.Item.Status == domain.StatusOpen {
			return cardID
		}
	}
	t.Fatalf("failure card %q did not open for run %q within six passes", cardID, runID)
	return ""
}

func seedNilFactsFailureCard(t *testing.T, f *workflowFixture, id domain.ItemID, runID domain.RunID, reason string) {
	t.Helper()
	ctx := context.Background()
	createdAt := time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)
	subjectRunID := runID
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        id,
		ProjectID: attemptSweepProject,
		Subject: domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &subjectRunID,
		},
		Type: domain.AttentionExecutionFailure, Priority: domain.PriorityHigh,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionStop},
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("build seeded card %q: %v", id, err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatalf("seed card %q: %v", id, err)
	}
}

func readCardRecord(t *testing.T, f *workflowFixture, id domain.ItemID) domain.AttentionItem {
	t.Helper()
	ctx := context.Background()
	var item domain.AttentionItem
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItemRecord(ctx, id)
		return err
	}); err != nil {
		t.Fatalf("read card %q: %v", id, err)
	}
	return item
}

func reattempt(t *testing.T, f *workflowFixture, parentRunID domain.RunID) engine.ProductionReattempt {
	t.Helper()
	retry, err := engine.ReattemptProductionRun(context.Background(), f.store, engine.ProductionReattemptSpec{
		ParentRunID: parentRunID, Reason: reattemptReason,
	})
	if err != nil {
		t.Fatalf("reattempt on %q: %v", parentRunID, err)
	}
	return retry
}

func TestReattemptSupersedesEarlierAttemptFailureCards(t *testing.T) {
	t.Parallel()
	f := openWideCapabilityRetryFixture(t, t.TempDir(), true)
	_, specificationRunID := driveApprovedCampaign(t, f)

	implCardID := driveRunToFailureCard(t, f, attemptSweepRunID)
	specCardID := domain.ItemID("execution-failure-inv-specify-" + string(specificationRunID))
	seedNilFactsFailureCard(t, f, specCardID, specificationRunID,
		"The specification stage ended without an accepted result.")

	quarantineID := domain.ItemID("production-marker-quarantined-1-" + string(attemptSweepRunID))
	seedNilFactsFailureCard(t, f, quarantineID, attemptSweepRunID,
		"A stored production marker could not be authenticated.")
	otherRunID := domain.RunID("run-unrelated")
	otherCardID := productionFailureCardID(otherRunID)
	if err := f.store.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.PutRun(context.Background(), domain.Run{
			ID: otherRunID, ProjectID: attemptSweepProject,
			SpecDigest: "sha256:unrelated-spec", PolicyDigest: "sha256:unrelated-policy", Stages: []domain.Stage{},
		})
	}); err != nil {
		t.Fatal(err)
	}
	seedNilFactsFailureCard(t, f, otherCardID, otherRunID,
		"An unrelated run's stage ended without an accepted result.")

	implBefore := readCardRecord(t, f, implCardID)
	specBefore := readCardRecord(t, f, specCardID)

	retry := reattempt(t, f, attemptSweepRunID)
	if !retry.Created || retry.Attempt.AttemptNumber != 2 {
		t.Fatalf("reattempt = %+v, want a created attempt 2", retry)
	}

	suffix := expectedSupersessionSuffix(2, reattemptReason)
	for _, tc := range []struct {
		name   string
		id     domain.ItemID
		before domain.AttentionItem
	}{
		{"implementation-run card", implCardID, implBefore},
		{"specification-run card", specCardID, specBefore},
	} {
		got := readCardRecord(t, f, tc.id)
		if got.Status != domain.StatusSuperseded {
			t.Errorf("%s status = %q, want superseded", tc.name, got.Status)
		}
		if got.ItemVersion != tc.before.ItemVersion+1 {
			t.Errorf("%s item_version = %d, want %d", tc.name, got.ItemVersion, tc.before.ItemVersion+1)
		}
		if got.DecidedAt != nil {
			t.Errorf("%s decided_at = %v, want nil (nothing was decided)", tc.name, got.DecidedAt)
		}
		if !strings.HasSuffix(got.Reason, suffix) {
			t.Errorf("%s reason = %q, want it to end with %q", tc.name, got.Reason, suffix)
		}
		if !strings.HasPrefix(got.Reason, tc.before.Reason) {
			t.Errorf("%s reason %q dropped the original text %q", tc.name, got.Reason, tc.before.Reason)
		}
		const wantConclusion = "Superseded by attempt 2 of this campaign; no recovery choice is needed."
		if c := got.Conclusion; c == nil || c.Cause != domain.ConcludedBySupersession || c.Reason != wantConclusion {
			t.Errorf("%s conclusion = %+v, want supersession with reason %q", tc.name, c, wantConclusion)
		}
	}

	for _, id := range []domain.ItemID{quarantineID, otherCardID} {
		got := readCardRecord(t, f, id)
		if got.Status != domain.StatusOpen {
			t.Errorf("card %q status = %q, want it left open", id, got.Status)
		}
		if strings.Contains(got.Reason, "Superseded by attempt") {
			t.Errorf("card %q reason %q was rewritten but should be untouched", id, got.Reason)
		}
	}

	implVersion := readCardRecord(t, f, implCardID).ItemVersion
	specVersion := readCardRecord(t, f, specCardID).ItemVersion
	replayAttemptTwoAdmission(t, f, retry)
	if got := readCardRecord(t, f, implCardID); got.ItemVersion != implVersion {
		t.Errorf("replay bumped implementation card version to %d, want %d", got.ItemVersion, implVersion)
	}
	if got := readCardRecord(t, f, specCardID); got.ItemVersion != specVersion {
		t.Errorf("replay bumped specification card version to %d, want %d", got.ItemVersion, specVersion)
	}
}

func replayAttemptTwoAdmission(t *testing.T, f *workflowFixture, retry engine.ProductionReattempt) {
	t.Helper()
	manifest := capabilityRetryManifest(t)
	resolved, err := domain.NewResolvedPolicy(retry.Attempt.ImplementationRunID,
		capabilityRetryPolicy(t, manifest, retry.Attempt.SpecificationRunID))
	if err != nil {
		t.Fatalf("build replay resolved policy: %v", err)
	}
	if _, err := engine.SubmitProductionRun(context.Background(), f.store, engine.ProductionRunSpec{
		RunID: retry.Attempt.ImplementationRunID, ProjectID: attemptSweepProject,
		SpecArtifactID: retry.SourceArtifactID, PolicyArtifactID: retry.PolicyArtifactID,
		ResolvedPolicy: resolved, Publication: retry.Publication,
		CampaignID: retry.Attempt.CampaignID, AttemptNumber: retry.Attempt.AttemptNumber,
		AttemptReason: retry.Attempt.Reason, ParentRunID: retry.Attempt.ParentRunID,
	}); err != nil {
		t.Fatalf("replay attempt 2 admission: %v", err)
	}
}

func TestReattemptLeavesConcludedFailureCardUntouched(t *testing.T) {
	t.Parallel()
	f := openWideCapabilityRetryFixture(t, t.TempDir(), true)
	driveApprovedCampaign(t, f)
	implCardID := driveRunToFailureCard(t, f, attemptSweepRunID)

	concluded := concludeCard(t, f, implCardID)

	reattempt(t, f, attemptSweepRunID)

	got := readCardRecord(t, f, implCardID)
	if got.Status != concluded.Status {
		t.Errorf("status = %q, want it left at %q", got.Status, concluded.Status)
	}
	if got.ItemVersion != concluded.ItemVersion {
		t.Errorf("item_version = %d, want it left at %d", got.ItemVersion, concluded.ItemVersion)
	}
	if got.Reason != concluded.Reason {
		t.Errorf("reason = %q, want it left at %q", got.Reason, concluded.Reason)
	}
}

func concludeCard(t *testing.T, f *workflowFixture, id domain.ItemID) domain.AttentionItem {
	t.Helper()
	ctx := context.Background()
	item := readCardRecord(t, f, id)
	item.Status = domain.StatusResolved
	item.ItemVersion++
	decidedAt := time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)
	item.DecidedAt = &decidedAt
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		item = domaintest.MustConclude(item)
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatalf("conclude card %q: %v", id, err)
	}
	return readCardRecord(t, f, id)
}

func TestThirdAttemptSupersedesSecondAttemptCard(t *testing.T) {
	t.Parallel()
	f := openWideCapabilityRetryFixture(t, t.TempDir(), true)
	campaignID, _ := driveApprovedCampaign(t, f)
	firstCardID := driveRunToFailureCard(t, f, attemptSweepRunID)

	second := reattempt(t, f, attemptSweepRunID)
	if second.Attempt.AttemptNumber != 2 {
		t.Fatalf("second attempt number = %d, want 2", second.Attempt.AttemptNumber)
	}
	secondRunID, err := engine.ProductionAttemptRunID(campaignID, 2)
	if err != nil {
		t.Fatalf("derive attempt 2 run: %v", err)
	}
	secondCardID := driveRunToFailureCard(t, f, secondRunID)

	firstAfterTwo := readCardRecord(t, f, firstCardID)
	if firstAfterTwo.Status != domain.StatusSuperseded {
		t.Fatalf("attempt 1 card status after attempt 2 = %q, want superseded", firstAfterTwo.Status)
	}

	third := reattempt(t, f, secondRunID)
	if third.Attempt.AttemptNumber != 3 {
		t.Fatalf("third attempt number = %d, want 3", third.Attempt.AttemptNumber)
	}

	secondCard := readCardRecord(t, f, secondCardID)
	if secondCard.Status != domain.StatusSuperseded {
		t.Errorf("attempt 2 card status = %q, want superseded", secondCard.Status)
	}
	if suffix := expectedSupersessionSuffix(3, reattemptReason); !strings.HasSuffix(secondCard.Reason, suffix) {
		t.Errorf("attempt 2 card reason = %q, want it to end with %q", secondCard.Reason, suffix)
	}

	firstAfterThree := readCardRecord(t, f, firstCardID)
	if firstAfterThree.ItemVersion != firstAfterTwo.ItemVersion {
		t.Errorf("attempt 1 card version = %d, want it unchanged at %d",
			firstAfterThree.ItemVersion, firstAfterTwo.ItemVersion)
	}
	if firstAfterThree.Reason != firstAfterTwo.Reason {
		t.Errorf("attempt 1 card reason changed to %q, want it unchanged", firstAfterThree.Reason)
	}
}
