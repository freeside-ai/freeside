package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (f *fixtures) putItem(ctx context.Context, tx *store.WriteTx) error {
	run, err := tx.GetRun(ctx, f.run.ID)
	if errors.Is(err, store.ErrNotFound) {
		f.run.TaskID = ""
		if err := tx.AssignTask(ctx, &f.run, nil); err != nil {
			return err
		}
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		run = f.run
	} else if err != nil {
		return err
	}
	f.run.TaskID = run.TaskID
	if f.item.Subject.Type == domain.SubjectRun && f.item.Subject.ID == domain.SubjectID(run.ID) {
		f.item.Subject.TaskID = &f.run.TaskID
		f.item.DisplayNames, err = tx.DisplayNamesFor(ctx, f.item.ProjectID, f.item.Subject)
		if err != nil {
			return err
		}
		surface, err := domain.NewDecisionSurface(f.item)
		if err != nil {
			return err
		}
		f.item.DecisionSurface = domain.DecisionSurfaceRef{Epoch: surface.Epoch, Digest: surface.Digest}
	}
	return tx.PutAttentionItem(ctx, f.item)
}

func fixedTaskGolden(value any) any {
	switch value := value.(type) {
	case domain.Run:
		value.TaskID = "task-1"
		return value
	case domain.AttentionItem:
		if value.Subject.TaskID != nil {
			value.Subject.TaskID = new(domain.TaskID("task-1"))
			if value.DisplayNames != nil {
				names := *value.DisplayNames
				if names.Task.Source == domain.DisplayNameSourceIdentifier {
					names.Task.Text = "task-1"
				}
				value.DisplayNames = &names
			}
		}
		return value
	}
	return value
}

var evidenceMetaTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func runMeta() domain.EvidenceMetadata {
	return domain.EvidenceMetadata{
		MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 1, CreatedAt: evidenceMetaTime,
		Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
	}
}

func claimMeta(mt domain.EvidenceMediaType) domain.EvidenceMetadata {
	return domain.EvidenceMetadata{
		MediaType: mt, SizeBytes: 1, CreatedAt: evidenceMetaTime,
		Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
	}
}

func claimTextMeta(text domain.ClaimText) domain.EvidenceMetadata {
	m := claimMeta(domain.EvidenceMediaType(text.MediaType))
	m.SizeBytes = int64(len(text.Content))
	return m
}

type fixtures struct {
	run          domain.Run
	conversation domain.Conversation
	invocation   domain.AgentInvocation
	artifact     domain.Artifact
	item         domain.AttentionItem
	delivery     domain.AttentionDelivery
	finding      domain.Finding
	class        domain.Classification
	policy       domain.ResolvedPolicy
	command      domain.Command
	device       domain.Device
	credential   domain.DeviceCredential
	pairingCode  domain.PairingCode
}

const fixtureRecipe = domain.Digest("sha256:recipe-approved")

func approvedFixtureRecipes() map[domain.Digest]bool {
	return map[domain.Digest]bool{fixtureRecipe: true}
}

func newFixtures(t *testing.T) fixtures {
	t.Helper()
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	recipe := fixtureRecipe
	approved := approvedFixtureRecipes()

	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "art-1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:log",
		Provenance: domain.Provenance{
			ProducerClass:            domain.ProducerVerifier,
			ProducerInvocationID:     "inv-1",
			HeadBinding:              domain.HeadBound,
			SourceHeadSHA:            "cafebabe",
			VerificationRecipeDigest: &recipe,
			SensitivityClass:         domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, approved)
	if err != nil {
		t.Fatalf("NewArtifact: %v", err)
	}

	acceptedAt := ts.Add(time.Minute)
	openedAt := ts.Add(5 * time.Minute)
	delivery := domain.AttentionDelivery{
		ItemID: "item-1", DeviceID: "device-1", Channel: "ntfy", Attempt: 1,
		SubmittedAt: ts, ChannelAcceptedAt: &acceptedAt, OpenedAt: &openedAt,
		Status: domain.DeliveryOpened,
	}

	runID := domain.RunID("run-1")
	convID := domain.ConversationID("conv-1")
	expires := ts.Add(24 * time.Hour)
	noticeReason := domain.CommitPlanNoticePresentButNotHonored
	claimText := domain.ClaimText{
		MediaType: domain.MediaTypeTextMarkdown,
		Content:   "All checks green; the diff touches only docs.",
	}
	displayNames := domain.DisplayNames{
		Project: domain.DisplayName{Text: "owner/repo", Source: domain.DisplayNameSourceName},
		Task:    domain.DisplayName{Text: "#724", Source: domain.DisplayNameSourceName},
	}
	diffStats := domain.DiffStats{
		FilesChanged: 12, Additions: 240, Deletions: 31,
		BaseSHA: "deadbeef", HeadSHA: "cafebabe",
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-1", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason:            "checks are green and the diff is ready",
		RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionReturnToAgent, domain.ActionDismiss},
		EvidenceSnapshot:  []domain.Artifact{artifact},
		AgentClaims: []domain.AgentClaim{{
			Label: "screenshot", Artifact: "art-2", Digest: "sha256:img",
			Provenance: domain.Provenance{
				ProducerClass:        domain.ProducerAgent,
				ProducerInvocationID: "inv-2",
				HeadBinding:          domain.HeadBound,
				SourceHeadSHA:        "cafebabe",
				SensitivityClass:     domain.SensitivityNormal,
			},
			Metadata: claimMeta(domain.EvidenceMediaImagePNG),
		}, {
			Label: "change summary", Artifact: "art-3", Digest: claimText.ComputeDigest(),
			Text: &claimText,
			Provenance: domain.Provenance{
				ProducerClass:        domain.ProducerAgent,
				ProducerInvocationID: "inv-2",
				HeadBinding:          domain.HeadBound,
				SourceHeadSHA:        "cafebabe",
				SensitivityClass:     domain.SensitivityNormal,
			},
			Metadata: claimTextMeta(claimText),
		}},
		PRHeadSHA: "cafebabe", PRReference: &domain.PRReference{Repo: "owner/repo", Number: 123},
		DisplayNames: &displayNames, DiffStats: &diffStats,
		CommitPlanNotice: &noticeReason, ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate,
		ConversationID:    &convID, CreatedAt: &ts, ExpiresWhen: &expires, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	item, err = item.WithTiming([]domain.AttentionDelivery{delivery})
	if err != nil {
		t.Fatalf("WithTiming: %v", err)
	}

	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: "cmd-1", DeviceID: "device-1", ItemID: item.ID,
		ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
		ArtifactDigests: item.ArtifactDigests, Action: domain.ActionOpenPR,
	})
	if err != nil {
		t.Fatalf("NewCommand: %v", err)
	}

	policy, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{{
		Key: "rein", Value: "tight",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: "sha256:preset"},
	}})
	if err != nil {
		t.Fatalf("NewResolvedPolicy: %v", err)
	}

	return fixtures{
		run: domain.Run{
			ID: "run-1", ProjectID: "proj-1",
			SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
			Stages: []domain.Stage{{
				ID: "stage-1", RunID: "run-1", Name: "implementation",
				Attempts: []domain.Attempt{{ID: "attempt-1", StageID: "stage-1", Number: 1, InvocationID: "inv-1"}},
			}},
		},
		conversation: domain.Conversation{ID: "conv-1", Status: domain.ConversationIdle, Messages: []domain.Message{{
			ID: "msg-1", ConversationID: "conv-1", Sequence: 1,
			Author: domain.AuthorUser, Body: "please proceed",
			Attachments: []domain.Digest{}, CreatedAt: ts,
		}}},
		invocation: domain.AgentInvocation{ID: "inv-1", InputIDs: []domain.ArtifactID{"art-1", "art-2"}},
		artifact:   artifact,
		item:       item,
		delivery:   delivery,
		finding: domain.Finding{
			ID: "find-1", RunID: "run-1", Source: "codex_github",
			Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 42, EndLine: 42}, Message: "unchecked error",
			RawText: "err not handled", CreatedAt: ts,
		},
		class: domain.Classification{
			FindingID: "find-1", Version: 1, Materiality: "medium", Confidence: "high", Note: "worth fixing",
		},
		policy:  policy,
		command: command,
		device: domain.Device{
			ID: "device-1", DisplayName: "Ben's iPhone",
			Status: domain.DeviceActive, PairedAt: ts,
			Scope: domain.DeviceScopeOperator,
		},
		credential: domain.DeviceCredential{ //nolint:gosec // fixture digest of a fixture string, not a credential
			DeviceID: "device-1", Kind: domain.CredentialHash, Credential: "sha256:4d1566a1d7df42a8517456d60ea06ed284e535cfe4c956aa6ee172dbcdf945f7",
		},
		pairingCode: domain.PairingCode{
			CodeHash: "sha256:e5da4a1cdb3c241cc8b3f2a9d7ba70a679960729bd9d8700791d412b34feef97", CreatedAt: ts, ExpiresAt: ts.Add(10 * time.Minute),
			Scope: domain.DeviceScopeOperator,
		},
	}
}

func projectedAttentionItem(t *testing.T, item domain.AttentionItem) domain.AttentionItem {
	t.Helper()
	surface, err := domain.NewDecisionSurface(item)
	if err != nil {
		t.Fatalf("NewDecisionSurface: %v", err)
	}
	item.DecisionSurface = domain.DecisionSurfaceRef{Epoch: surface.Epoch, Digest: surface.Digest}
	item.Recommendation = nil
	return item
}
