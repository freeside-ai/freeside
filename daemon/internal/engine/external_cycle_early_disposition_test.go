package engine

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	earlyDispositionRun           = domain.RunID("run-early-external")
	earlyDispositionReviewerID    = int64(41)
	earlyDispositionReviewerLogin = "codex[bot]"
)

var (
	earlyDispositionBase = strings.Repeat("1", 40)
	earlyDispositionHead = strings.Repeat("a", 40)
	earlyDispositionAt   = time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
)

type earlyExternalDispositionFixture struct {
	st       *store.Store
	lane     *productionPublicationWorkflow
	task     productionPublicationTask
	record   domain.ReviewRecord
	external domain.Finding
	internal domain.Finding
}

func putEarlyDispositionReview(
	t *testing.T, st *store.Store, round int, findings ...domain.Finding,
) domain.ReviewRecord {
	t.Helper()
	ctx := t.Context()
	invocation := domain.InvocationID("review-early-external-" + strings.Repeat("r", round))
	outcome := domain.ReviewClean
	var ids []domain.FindingID
	for _, finding := range findings {
		outcome = domain.ReviewFindings
		ids = append(ids, finding.ID)
	}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: invocation, RunID: earlyDispositionRun, Round: round,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, earlyDispositionRun, invocation),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             earlyDispositionBase, HeadSHA: earlyDispositionHead,
		CompletedAt:        earlyDispositionAt.Add(time.Duration(round) * time.Minute),
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            outcome, FindingIDs: ids,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewRecord(ctx, record, findings)
	}); err != nil {
		t.Fatal(err)
	}
	return record
}

func seedPublishedReadyItem(t *testing.T, st *store.Store) (domain.Run, domain.AttentionItem) {
	t.Helper()
	ctx := t.Context()
	invocationID := domain.InvocationID("inv-early-external")
	stageID := domain.StageID("stage-early-external")
	attemptID := domain.AttemptID("attempt-early-external")
	policy, err := domain.NewResolvedPolicy(earlyDispositionRun, []domain.PolicyKey{{
		Key: "driver", Value: "claude", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	runID := earlyDispositionRun
	run := domain.Run{
		ID: runID, ProjectID: "project-1",
		SpecDigest: domain.Digest("sha256:" + strings.Repeat("5", 64)), PolicyDigest: policy.Digest,
		Stages: []domain.Stage{{
			ID: stageID, RunID: runID, Name: "implementation",
			Attempts: []domain.Attempt{{ID: attemptID, StageID: stageID, Number: 1, InvocationID: invocationID}},
		}},
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ProductionReadyItemID(runID), ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason: "published", RequestedDecision: []domain.Action{domain.ActionOpenPR},
		PRHeadSHA: earlyDispositionHead, PRReference: &domain.PRReference{Repo: "owner/repo", Number: 450},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatal(err)
	}
	admittedAt := earlyDispositionAt.Add(-time.Hour)
	recordPublishedReadyItem(t, st, item, domain.ExecutionAdmissionInput{
		InvocationID: invocationID, RunID: runID, StageID: stageID, AttemptID: attemptID,
		Backend: "early-external-test", Capabilities: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: domain.EgressCleanVerification,
		ImageRef:      new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("a", 64))),
		SpecDigest:    run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: "sha256:input",
		Base:      domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "main", BaseSHA: earlyDispositionBase},
		Workspace: "workspace", AdmittedAt: admittedAt,
	}, "sha256:manifest")
	return run, item
}

func recordPublishedReadyItem(
	t *testing.T, st *store.Store, item domain.AttentionItem,
	input domain.ExecutionAdmissionInput, manifestDigest domain.Digest,
) {
	t.Helper()
	ctx := t.Context()
	admission, err := domain.NewExecutionAdmission(input)
	if err != nil {
		t.Fatal(err)
	}
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: input.InvocationID, AdmissionID: admission.ID,
		ObservedBaseSHA: input.Base.BaseSHA, HeadSHA: item.PRHeadSHA,
		ManifestDigest: manifestDigest, RecordedAt: input.AdmittedAt.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	identity := domain.Digest("sha256:" + strings.Repeat("a", 64))
	publicationInvocationID := domain.InvocationID("publish-production-" + string(input.RunID))
	intent, err := json.Marshal(publicationrecord.Intent{
		FormatVersion: publicationrecord.IntentFormatCurrent,
		Identity:      identity, InvocationID: publicationInvocationID,
		Branch: "feat/meaningful-task", Repo: "owner/repo", BaseRef: "main",
		SourceHeadSHA:         item.PRHeadSHA,
		AuthorizationID:       domain.Digest("sha256:" + strings.Repeat("c", 64)),
		ProducingInvocationID: input.InvocationID, ReservationRunID: input.RunID,
	})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := json.Marshal(publicationrecord.Outcome{
		Identity: identity, Repo: "owner/repo", BaseRef: "main",
		HeadSHA: item.PRHeadSHA, Branch: "feat/meaningful-task",
		PRNumber: 450, EvidenceEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	intentKey := "publish/" + string(publicationInvocationID) + "/publish.publication"
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordExecutionAdmission(ctx, admission); err != nil {
			return err
		}
		if err := tx.RecordExecutionExport(ctx, export); err != nil {
			return err
		}
		if _, _, err := tx.EnqueueOutbox(ctx, intentKey, "publish.publication", intent); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, intentKey); err != nil {
			return err
		}
		if _, _, err := tx.RecordInbox(ctx, "publish.outcome/"+string(identity), "publish.outcome", outcome); err != nil {
			return err
		}
		return tx.RecordReadyItemPRBinding(ctx, domain.ReadyItemPRBinding{
			ItemID: item.ID, RunID: input.RunID, ProducingInvocationID: input.InvocationID,
			PublicationInvocationID: publicationInvocationID,
			PublicationIdentity:     identity, Repo: "owner/repo",
			RepositoryID: 424242, PRNumber: 450,
			BaseRef: "main", HeadSHA: item.PRHeadSHA,
			RecordedAt: input.AdmittedAt.Add(2 * time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func admitEarlyDispositionReviewer(t *testing.T, st *store.Store) domain.AutomationTrustProfile {
	t.Helper()
	ctx := t.Context()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: "owner/repo", RepositoryID: 424242,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
		ExternalReviewers: []domain.ExternalReviewer{{
			Forge: domain.ExternalReviewForgeGitHub, AccountID: earlyDispositionReviewerID,
			Login: earlyDispositionReviewerLogin, Authority: domain.ExternalReviewDriveRound,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := earlyDispositionAt.Add(time.Minute)
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordInactiveTrustProfile(ctx, profile, at); err != nil {
			return err
		}
		return tx.ActivateTrustProfile(ctx, "owner/repo", profile.ProfileDigest, at)
	}); err != nil {
		t.Fatal(err)
	}
	return profile
}

func seedEarlyExternalDisposition(t *testing.T) earlyExternalDispositionFixture {
	t.Helper()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
	})
	run, item := seedPublishedReadyItem(t, st)
	prior := putEarlyDispositionReview(t, st, 1)
	profile := admitEarlyDispositionReviewer(t, st)
	external, err := domain.NewExternalFinding(domain.ExternalFindingInput{
		RunID: run.ID, Forge: domain.ExternalReviewForgeGitHub,
		ReviewerAccountID: earlyDispositionReviewerID, ReviewerLogin: earlyDispositionReviewerLogin,
		ThreadID: "PRRT_kwDOexample", HeadSHA: earlyDispositionHead,
		Message: "unchecked error", RawText: "P1: the error return is dropped", CreatedAt: earlyDispositionAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	authority := domain.PublicationSuccessor{
		Version: domain.PublicationExternalReviewVersion, Origin: domain.PublicationSuccessorExternalReview,
		RunID: run.ID, PredecessorItemID: item.ID,
		PriorReviewInvocationID: prior.InvocationID, ReviewRound: prior.Round + 1,
		Reentry:           &domain.PublicationSuccessorReentry{BaseSHA: earlyDispositionBase, HeadSHA: earlyDispositionHead},
		ExternalFindingID: external.ID, AdmittingProfileDigest: profile.ProfileDigest,
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutExternalFinding(ctx, external); err != nil {
			return err
		}
		superseded := item
		superseded.Status = domain.StatusSuperseded
		superseded.ItemVersion++
		return tx.PutAttentionItem(ctx, domaintest.MustConclude(superseded))
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordPublicationSuccessor(ctx, authority)
	}); err != nil {
		t.Fatal(err)
	}
	internal := domain.Finding{
		ID: "finding-early-internal", RunID: run.ID, Source: "codex_local",
		Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 1, EndLine: 1},
		Message:  "finding early internal", RawText: "finding early internal", CreatedAt: earlyDispositionAt,
	}
	record := putEarlyDispositionReview(t, st, authority.ReviewRound, internal)
	var entries []domain.FindingAdjudicationEntry
	for _, id := range []domain.FindingID{external.ID, internal.ID} {
		entry, err := domain.NewModelAdjudicationEntry(id, domain.GoalContradictory, nil, domain.RouteDecline,
			domain.ConfidenceHigh, "authorizes the final disposition", nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	artifact, err := domain.NewFindingAdjudication(run.ID, record.Round,
		run.SpecDigest, domain.Digest("sha256:"+strings.Repeat("d", 64)), run.PolicyDigest,
		entries, "", earlyDispositionAt.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutFindingAdjudication(ctx, artifact); err != nil {
			return err
		}
		return tx.PutExternalFindingDisposition(ctx, domain.ExternalFindingDisposition{
			FindingID: external.ID, RunID: run.ID, Round: record.Round,
			Disposition: domain.ReviewDispositionDeclined, Reason: "declined early with a reply",
			AdjudicationDigest: &artifact.Digest, CreatedAt: earlyDispositionAt.Add(2 * time.Hour),
		})
	}); err != nil {
		t.Fatal(err)
	}
	return earlyExternalDispositionFixture{
		st:       st,
		lane:     &productionPublicationWorkflow{store: st},
		task:     newReentryTask(run.ProjectID, authority),
		record:   record,
		external: external,
		internal: internal,
	}
}

func TestPerFindingCardKeepsAnEarlyDispositionedExternalFindingBound(t *testing.T) {
	t.Parallel()
	f := seedEarlyExternalDisposition(t)
	binding, err := f.lane.routedReviewDisputeBinding(t.Context(), f.task, f.record, []domain.FindingID{f.internal.ID})
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.FindingID{f.external.ID, f.internal.ID}
	slices.Sort(want)
	if !slices.Equal(binding.FindingIDs, want) {
		t.Fatalf("binding finding IDs = %v, want the whole stored batch %v", binding.FindingIDs, want)
	}
}

func TestExternalFindingDispositionIsReadFromTheExternalOutcomeTable(t *testing.T) {
	t.Parallel()
	f := seedEarlyExternalDisposition(t)
	ctx := t.Context()
	if err := f.st.Read(ctx, func(tx *store.ReadTx) error {
		recorded, err := findingDispositionRecorded(ctx, tx, f.external, f.record.Round)
		if err != nil {
			return err
		}
		if !recorded {
			t.Fatal("external finding's stored disposition was not found")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
