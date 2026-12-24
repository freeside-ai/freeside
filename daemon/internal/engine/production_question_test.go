package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type blockedImplementationFixture struct {
	specificationFixture
	engine     *Engine
	driver     *execfake.StageDriver
	run        domain.Run
	attempt    domain.Attempt
	blocked    domain.BlockedOutcome
	blockedRaw []byte
}

func newBlockedImplementationFixture(t *testing.T, kind domain.BlockedKind, summary string) blockedImplementationFixture {
	t.Helper()
	return newBlockedImplementationFixtureWith(t, kind, summary, decisionsFixture())
}

func newBlockedImplementationFixtureWithDecisions(
	t *testing.T, kind domain.BlockedKind, edit func([]domain.Decision),
) blockedImplementationFixture {
	t.Helper()
	decisions := decisionsFixture()
	edit(decisions)
	return newBlockedImplementationFixtureWith(t, kind, exec.TruncateSummary(decisions[0].Question), decisions)
}

func newBlockedImplementationFixtureWith(
	t *testing.T, kind domain.BlockedKind, summary string, decisions []domain.Decision,
) blockedImplementationFixture {
	return newBlockedImplementationFixtureCore(t, kind, summary, decisions, false, nil)
}

func newBlockedImplementationCampaignFixture(
	t *testing.T, kind domain.BlockedKind, summary string,
) blockedImplementationFixture {
	return newBlockedImplementationFixtureCore(t, kind, summary, decisionsFixture(), true, nil)
}

func newBlockedImplementationFixtureCore(
	t *testing.T, kind domain.BlockedKind, summary string, decisions []domain.Decision, campaign bool,
	extraPolicyKeys []domain.PolicyKey,
) blockedImplementationFixture {
	t.Helper()
	f := newSpecificationFixture(t, false, 4)
	if len(extraPolicyKeys) > 0 {
		keys := append(slices.Clone(f.policy.Keys), extraPolicyKeys...)
		updatedPolicy, err := domain.NewResolvedPolicy(f.policy.RunID, keys)
		if err != nil {
			t.Fatal(err)
		}
		f.policy = updatedPolicy
		f.policyArt = testSpecificationArtifact(t, "resolved-policy-with-paths", domain.ArtifactKindPolicy,
			updatedPolicy.Digest, domain.ProducerDaemon, "policy-resolver")
		policyBody, err := json.Marshal(updatedPolicy.Keys)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.blobs.Put(f.policyArt.Digest, strings.NewReader(string(policyBody))); err != nil {
			t.Fatal(err)
		}
		if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
			return tx.PutArtifact(t.Context(), f.policyArt)
		}); err != nil {
			t.Fatal(err)
		}
	}
	driver := f.newDriver(t)
	blocked := domain.BlockedOutcome{
		Version: domain.BlockedOutcomeEncodingVersion, Kind: kind, Decisions: decisions,
	}
	body, err := domain.EncodeBlockedOutcome(blocked)
	if err != nil {
		t.Fatal(err)
	}
	digest := domain.Digest(contentaddr.Sum(body))
	specRunID := domain.RunID("specification-run")
	if campaign {
		specRunID, err = SpecificationRunIDForImplementation("implementation-run")
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := specifyfake.Script(driver, specificationInvocationID(specRunID, 1), 0, 0,
		specify.Output{Specification: &specify.Specification{
			Summary: "The implementation plan is ready.", Body: "# Specification\n\nImplement the bounded workflow.",
			Addressals: []specify.Addressal{},
		}}); err != nil {
		t.Fatal(err)
	}
	implementationID := productionInvocationID("implementation-run")
	driver.Script(implementationID, execfake.StageScript{
		Outcome: execfake.OutcomeBlocked,
		Result:  exec.StageResult{Artifacts: []domain.Digest{digest}, Summary: summary},
	})
	if campaign {
		submitBlockedCampaign(t, f, specRunID)
	} else {
		f.submit(t)
	}
	engine := f.newEngine(t, driver)
	if result, err := engine.Reconcile(t.Context()); err != nil || result.ResultsAccepted != 1 {
		t.Fatalf("specification reconcile = %+v, %v", result, err)
	}
	if _, err := f.blobs.Put(digest, strings.NewReader(string(body))); err != nil {
		t.Fatal(err)
	}
	claim := domain.AgentClaim{
		Label: export.BlockedEvidenceLabel, Artifact: domain.ArtifactID("blocked-" + implementationID),
		Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: implementationID,
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: int64(len(body)),
			CreatedAt: f.now.UTC(), Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
		},
	}
	artifactMetadata := claim.Metadata
	artifactMetadata.Source = domain.EvidenceSourceRun
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: claim.Artifact, Type: domain.ArtifactKindEvidence, Digest: claim.Digest,
		Provenance: claim.Provenance, Metadata: artifactMetadata,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutArtifact(t.Context(), artifact); err != nil {
			return err
		}
		return tx.PutAgentClaims(t.Context(), implementationID, []domain.AgentClaim{claim})
	}); err != nil {
		t.Fatal(err)
	}
	var entry store.QueueEntry
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(t.Context(), string(implementationID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	request, err := decodeProductionRequest(entry)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := engine.loadProductionBinding(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	stage, ok := findProductionStage(binding.run)
	if !ok {
		t.Fatal("approved implementation has no production stage")
	}
	admission, base, admitted, err := engine.admitAttempt(t.Context(), binding, stage, implementationID)
	if err != nil || !admitted {
		t.Fatalf("admit implementation = admitted %t, %v", admitted, err)
	}
	_, effective, bound, err := engine.recordAttempt(
		t.Context(), binding.run.ID, stage.ID, implementationID, binding.purpose, entry.Status, new(store.OfferAdmission(admission)), base,
	)
	if err != nil || !bound {
		t.Fatalf("record implementation attempt = bound %t, %v", bound, err)
	}
	if err := driver.Start(t.Context(), implementationID, exec.StartSpecFromAdmission(effective)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.MarkOutboxDispatched(t.Context(), string(implementationID)); err != nil {
			return err
		}
		invocation := implementationID
		return tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
			RunID: binding.run.ID, Kind: domain.MilestoneInvocationStarted,
			InvocationID: &invocation, RecordedAt: f.now.UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	run, err := f.run("implementation-run")
	if err != nil {
		t.Fatal(err)
	}
	stage, ok = findProductionStage(run)
	if !ok {
		t.Fatal("started implementation has no production stage")
	}
	if len(stage.Attempts) != 1 {
		t.Fatalf("implementation run stages = %+v", run.Stages)
	}
	return blockedImplementationFixture{
		specificationFixture: f, engine: engine, driver: driver, run: run,
		attempt: stage.Attempts[0], blocked: blocked, blockedRaw: body,
	}
}

func submitBlockedCampaign(t *testing.T, f specificationFixture, specRunID domain.RunID) {
	t.Helper()
	campaignID, err := ProductionCampaignIDForImplementation("implementation-run")
	if err != nil {
		t.Fatal(err)
	}
	resolvedPolicy, err := domain.NewResolvedPolicy(specRunID, f.policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	policyArtifact := testSpecificationArtifact(t, "campaign-resolved-policy", domain.ArtifactKindPolicy,
		resolvedPolicy.Digest, domain.ProducerDaemon, "policy-resolver")
	policyBody, err := json.Marshal(resolvedPolicy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.blobs.Put(policyArtifact.Digest, strings.NewReader(string(policyBody))); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutArtifact(t.Context(), policyArtifact)
	}); err != nil {
		t.Fatal(err)
	}
	publication := ProductionPublication{
		Title: "Implement approved work item", Body: "Implements the operator-approved specification.",
		CommitAuthor: ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
	}
	publicationBytes, err := json.Marshal(publication)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SubmitSpecificationRun(t.Context(), f.store, SpecificationRunSpec{
		SpecificationRunID: specRunID, ImplementationRunID: "implementation-run",
		ProjectID: "project-1", SourceArtifactID: f.source.ID, PolicyArtifactID: policyArtifact.ID,
		ResolvedPolicy: resolvedPolicy, Publication: publication,
		PublicationBytes: publicationBytes, PublicationDigest: domain.Digest(contentaddr.Sum(publicationBytes)),
		CampaignID: campaignID, AttemptNumber: 1,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f blockedImplementationFixture) questionID() domain.ItemID {
	return productionQuestionItemID(f.attempt.InvocationID)
}

func TestBlockedImplementationTerminalCreatesQuestionWithoutPublication(t *testing.T) {
	t.Parallel()
	f := newBlockedImplementationFixture(t, domain.BlockedKindOwnerDecision, decisionsFixture()[0].Question)
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertQuestion(t)

	_, before := f.item(t, f.questionID())
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("replayed reconcile: %v", err)
	}
	reopened := f.reopen(t)
	if _, err := reopened.newEngine(t, reopened.newDriver(t)).Reconcile(t.Context()); err != nil {
		t.Fatalf("restarted reconcile: %v", err)
	}
	f.specificationFixture = reopened
	if _, after := f.item(t, f.questionID()); after.EntityVersion != before.EntityVersion {
		t.Fatalf("replay advanced the question item to version %d", after.EntityVersion)
	}
}

func TestBlockedImplementationTerminalBoundsItsSummary(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("Which retention period applies to exported logs? ", 20)
	f := newBlockedImplementationFixtureWithDecisions(t, domain.BlockedKindOwnerDecision, func(d []domain.Decision) {
		d[0].Question = strings.TrimSpace(long)
	})
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertQuestion(t)
	item, _ := f.item(t, f.questionID())
	if item.Reason != strings.TrimSpace(long) || len(item.Reason) <= exec.MaxSummaryBytes {
		t.Fatalf("item reason = %d bytes, want the full question", len(item.Reason))
	}
}

func TestBlockedImplementationTerminalWithDriverOutcomeIsStillCollected(t *testing.T) {
	t.Parallel()
	f := newBlockedImplementationFixture(t, domain.BlockedKindScopeExpansion, decisionsFixture()[0].Question)
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(t.Context(), f.attempt.InvocationID)
		if err != nil {
			return err
		}
		return tx.RecordExecutionOutcome(t.Context(), domain.ExecutionOutcome{
			InvocationID: f.attempt.InvocationID, AdmissionID: admission.ID,
			Status: domain.ExecutionOutcomeBlocked, Summary: f.blocked.Decisions[0].Question,
			RecordedAt: f.now.Add(time.Minute).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertQuestion(t)
}

func TestBlockedImplementationTerminalRejectsMismatchedOutcome(t *testing.T) {
	t.Parallel()
	f := newBlockedImplementationFixture(t, domain.BlockedKindOwnerDecision, "a different question")
	if _, err := f.engine.Reconcile(t.Context()); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("reconcile with a mismatched summary = %v, want ErrParentKeyMismatch", err)
	}
	if _, err := f.signet.GetAttentionItem(t.Context(), f.questionID()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("question item after a rejected terminal = %v, want ErrNotFound", err)
	}
}

func (f blockedImplementationFixture) assertQuestion(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	item, _ := f.item(t, f.questionID())
	facts := item.AgentQuestion
	if item.Type != domain.AttentionAgentQuestion || item.Subject.RunID == nil || *item.Subject.RunID != f.run.ID ||
		item.InterruptionClass != domain.InterruptionExceptional || item.Priority != domain.PriorityNormal ||
		item.Status != domain.StatusOpen ||
		!reflect.DeepEqual(item.RequestedDecision, []domain.Action{domain.ActionAnswerAndRetry, domain.ActionStop}) ||
		facts == nil || facts.Stage != domain.StageNameImplementation || facts.InvocationID != f.attempt.InvocationID ||
		facts.Kind == nil || *facts.Kind != f.blocked.Kind || !reflect.DeepEqual(facts.Decisions, f.blocked.Decisions) ||
		len(item.AgentClaims) != 1 || item.AgentClaims[0].Label != domain.AgentQuestionClaimLabel ||
		item.AgentClaims[0].Digest != domain.Digest(contentaddr.Sum(f.blockedRaw)) ||
		item.AgentClaims[0].Provenance.ProducerInvocationID != f.attempt.InvocationID {
		t.Fatalf("question item = %#v", item)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetAttentionItem(ctx, domain.ItemID("execution-failure-"+string(f.attempt.InvocationID))); !errors.Is(err, store.ErrNotFound) {
			return errors.New("blocked terminal created an execution_failure item")
		}
		if _, err := tx.GetOutbox(ctx, productionPublicationTaskKey(f.run.ID)); !errors.Is(err, store.ErrNotFound) {
			return errors.New("blocked terminal enqueued a publication task")
		}
		if _, err := tx.GetExecutionExportRecord(ctx, f.attempt.InvocationID); !errors.Is(err, store.ErrNotFound) {
			return errors.New("blocked terminal recorded an execution export")
		}
		outcome, err := tx.GetExecutionOutcomeRecord(ctx, f.attempt.InvocationID)
		if err != nil {
			return err
		}
		if outcome.Status != domain.ExecutionOutcomeBlocked ||
			outcome.Summary != exec.TruncateSummary(f.blocked.Decisions[0].Question) {
			return errors.New("blocked outcome record disagrees with the terminal")
		}
		entry, err := tx.GetInbox(ctx, string(f.attempt.InvocationID))
		if err != nil {
			return err
		}
		var terminal productionTerminalRecord
		if err := json.Unmarshal(entry.Payload, &terminal); err != nil {
			return err
		}
		if terminal.Status != exec.StatusBlocked || terminal.HeadSHA != "" {
			return errors.New("recorded terminal is not a blocked terminal without a head")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBlockedImplementationAnswerRetriesImplementer(t *testing.T) {
	t.Parallel()
	f := newBlockedImplementationFixture(t, domain.BlockedKindOwnerDecision, decisionsFixture()[0].Question)
	f.engine.productionPublication = &productionPublicationWorkflow{
		store: f.store, attention: f.signet, artifacts: f.blobs,
		now: func() time.Time { return *f.now },
	}
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertQuestion(t)
	specDigestBefore := f.run.SpecDigest

	snapshot, err := f.signet.GetAttentionItem(t.Context(), f.questionID())
	if err != nil {
		t.Fatal(err)
	}
	route := domain.AnswerRouteRetryImplementation
	const answer = "Current and previous: keep both adapters."
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: "answer-implementation", DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: f.questionID(), Action: domain.ActionAnswerAndRetry,
			ItemVersion: snapshot.Item.ItemVersion, ArtifactDigests: snapshot.Item.ArtifactDigests,
			Message: answer, AnswerRoute: &route,
		},
	}); err != nil {
		t.Fatal(err)
	}
	created, err := f.engine.reconcileOperatorFeedback(t.Context())
	if err != nil || created != 1 {
		t.Fatalf("reconcileOperatorFeedback = %d, %v", created, err)
	}
	feedbackID := operatorFeedbackInvocationID("answer-implementation")
	var (
		entry   store.QueueEntry
		run     domain.Run
		pending []store.QueueEntry
	)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		if entry, err = tx.GetOutbox(t.Context(), string(feedbackID)); err != nil {
			return err
		}
		if run, err = tx.GetRun(t.Context(), f.run.ID); err != nil {
			return err
		}
		pending, err = tx.ListPendingOutbox(t.Context(), KindSpecificationInvocationRequested)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	request, err := decodeOperatorFeedbackRequest(entry)
	if err != nil || request.RunID != f.run.ID || request.SourceInvocationID != f.attempt.InvocationID ||
		request.CommandID != "answer-implementation" || request.HeadSHA != "" {
		t.Fatalf("operator feedback request = %#v, %v", request, err)
	}
	body, err := loadArtifactBlob(f.blobs, request.InputArtifactDigest)
	if err != nil {
		t.Fatal(err)
	}
	var input operatorFeedbackInput
	if err := json.Unmarshal(body, &input); err != nil {
		t.Fatal(err)
	}
	if input.Feedback != answer || !reflect.DeepEqual(input.Question, snapshot.Item.AgentQuestion) {
		t.Fatalf("implementation answer input = %#v, want answer and authenticated question", input)
	}
	if run.SpecDigest != specDigestBefore {
		t.Fatalf("retry changed the specification digest to %s", run.SpecDigest)
	}
	if len(pending) != 0 {
		t.Fatalf("retry_implementation enqueued %d specification requests", len(pending))
	}
	if replay, err := f.engine.reconcileOperatorFeedback(t.Context()); err != nil || replay != 0 {
		t.Fatalf("replayed feedback reconciliation = %d, %v", replay, err)
	}
}

func setupPrePublicationFeedbackEngineFixture(
	t *testing.T, mode domain.OperatingMode, commandID string,
) (blockedImplementationFixture, domain.InvocationID, domain.ExecutionAdmission, ProductionPublication, domain.AutomationTrustProfile) {
	t.Helper()
	ctx := t.Context()
	pathKey := domain.PolicyKey{
		Key: "paths", Value: "README.md",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenancePreset,
			Digest: domain.Digest(contentaddr.Sum([]byte("pre-pub-policy-paths"))),
		},
	}
	f := newBlockedImplementationFixtureCore(
		t, domain.BlockedKindOwnerDecision, decisionsFixture()[0].Question, decisionsFixture(), false,
		[]domain.PolicyKey{pathKey},
	)
	f.engine.productionPublication = &productionPublicationWorkflow{
		store: f.store, attention: f.signet, artifacts: f.blobs,
		now: func() time.Time { return *f.now },
	}
	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile blocked implementation: %v", err)
	}
	snapshot, err := f.signet.GetAttentionItem(ctx, f.questionID())
	if err != nil {
		t.Fatal(err)
	}
	route := domain.AnswerRouteRetryImplementation
	if _, err := f.signet.Submit(ctx, signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: f.questionID(), Action: domain.ActionAnswerAndRetry,
			ItemVersion: snapshot.Item.ItemVersion, ArtifactDigests: snapshot.Item.ArtifactDigests,
			Message: "Keep both adapters.", AnswerRoute: &route,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if created, err := f.engine.reconcileOperatorFeedback(ctx); err != nil || created != 1 {
		t.Fatalf("reconcileOperatorFeedback = %d, %v", created, err)
	}
	feedbackID := operatorFeedbackInvocationID(commandID)
	stageID := operatorFeedbackStageID(feedbackID)
	base := domain.BaseRevision{
		Repo: "owner/repo", RepositoryID: 1,
		BaseRef: "refs/heads/main", BaseSHA: strings.Repeat("1", 40),
	}
	profileDigest := seedUnattendedAdmissionTrust(t, f.store, base)
	var (
		profile     domain.AutomationTrustProfile
		publication ProductionPublication
		inv         domain.AgentInvocation
		run         domain.Run
	)
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if profile, err = tx.GetTrustProfile(ctx, profileDigest); err != nil {
			return err
		}
		if inv, err = tx.GetAgentInvocation(ctx, feedbackID); err != nil {
			return err
		}
		if run, err = tx.GetRun(ctx, f.run.ID); err != nil {
			return err
		}
		entry, err := tx.GetOutbox(ctx, string(productionInvocationID(f.run.ID)))
		if err != nil {
			return err
		}
		marker, err := authenticateProductionMarker(entry, f.run.ID)
		if err != nil {
			return err
		}
		publication = marker.Publication
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	inputDigest, err := inv.ComputeInputDigest()
	if err != nil {
		t.Fatal(err)
	}
	var trustDigest *domain.Digest
	if mode == domain.ModeUnattended {
		trustDigest = &profileDigest
	}
	ceiling, _ := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	identity := domain.AuthIdentityID("auth-1")
	imageRef := domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: feedbackID, RunID: run.ID, StageID: stageID, AttemptID: attemptIDFor(feedbackID),
		Backend: string(domain.BackendFreshVMReadOnlyVolumeHandoff), BackendConfigurationDigest: unattendedConfigDigest,
		Capabilities: ceiling, OperatingMode: mode, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: domain.EgressProviderOnly, ImageRef: &imageRef,
		SpecDigest: run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: inputDigest,
		Base: base, Workspace: "workspace-1", AuthIdentityID: &identity,
		TrustProfileDigest: trustDigest, AdmittedAt: f.now.UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		for index := range run.Stages {
			if run.Stages[index].ID == stageID {
				run.Stages[index].Attempts = append(run.Stages[index].Attempts, domain.Attempt{
					ID: attemptIDFor(feedbackID), StageID: stageID, Number: 1, InvocationID: feedbackID,
				})
				break
			}
		}
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.RecordExecutionAdmission(ctx, admission); err != nil {
			return err
		}
		return tx.MarkOutboxDispatched(ctx, string(feedbackID))
	}); err != nil {
		t.Fatal(err)
	}
	f.run, err = f.runByID(ctx, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return f, feedbackID, admission, publication, profile
}

func (f blockedImplementationFixture) runByID(ctx context.Context, runID domain.RunID) (domain.Run, error) {
	var run domain.Run
	err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, runID)
		return err
	})
	return run, err
}

func buildPrePublicationFeedbackExportAndReplay(
	t *testing.T,
	st *store.Store,
	runID domain.RunID,
	admission domain.ExecutionAdmission,
	publication ProductionPublication,
	profile domain.AutomationTrustProfile,
	headSHA string,
	commitDate time.Time,
) (domain.ExecutionExport, ProductionReplay) {
	t.Helper()
	var resolved domain.ResolvedPolicy
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		resolved, err = tx.GetResolvedPolicy(t.Context(), runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	allowedPaths, err := productionReplayAllowedPaths(productionBinding{
		run: domain.Run{ID: runID}, admission: admission, resolvedPolicy: resolved,
	})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := (importer.Policy{Allowlist: allowedPaths}).WithProtectedPaths(profile)
	if err != nil {
		t.Fatal(err)
	}
	blob := []byte("candidate-" + headSHA)
	blobDigest := export.Digest(digestProductionBytes(blob))
	mode := "0644"
	size := int64(len(blob))
	manifest := export.Manifest{
		Version: export.ManifestVersion,
		Entries: []export.Entry{{
			Path: "README.md", Kind: export.EntryRegular, Mode: &mode, Size: &size, Digest: &blobDigest,
		}},
	}
	manifestBytes, err := manifest.Encode()
	if err != nil {
		t.Fatal(err)
	}
	manifestDigest := digestProductionBytes(manifestBytes)
	replay := ProductionReplay{
		InvocationID: admission.InvocationID, ObservedBaseSHA: admission.Base.BaseSHA,
		HeadSHA: headSHA, Manifest: manifest, ManifestDigest: manifestDigest,
		ImportOptions: importer.Options{
			BaseSHA: admission.Base.BaseSHA, CommitDate: commitDate,
			AuthorName: publication.CommitAuthor.Name(), AuthorEmail: publication.CommitAuthor.Email(),
			Policy: policy,
		},
	}
	exported, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: headSHA,
		ManifestDigest: manifestDigest, RecordedAt: commitDate.Add(10 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	return exported, replay
}

func TestPrePublicationFeedbackRecordExecutionExport(t *testing.T) {
	t.Parallel()
	t.Run("unattended_queues_and_replays_idempotently", func(t *testing.T) {
		t.Parallel()
		f, feedbackID, admission, publication, profile := setupPrePublicationFeedbackEngineFixture(
			t, domain.ModeUnattended, "engine-pre-pub-unattended",
		)
		exported, replay := buildPrePublicationFeedbackExportAndReplay(
			t, f.store, f.run.ID, admission, publication, profile, strings.Repeat("a", 40), f.now.UTC(),
		)
		if err := RecordExecutionExport(t.Context(), f.store, exported, replay, nil, nil); err != nil {
			t.Fatalf("first RecordExecutionExport: %v", err)
		}
		if err := RecordExecutionExport(t.Context(), f.store, exported, replay, nil, nil); err != nil {
			t.Fatalf("replayed RecordExecutionExport: %v", err)
		}
		var task productionPublicationTask
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			entry, err := tx.GetOutbox(t.Context(), productionPublicationTaskKey(f.run.ID))
			if err != nil {
				return err
			}
			task, err = decodeProductionPublicationTask(entry)
			return err
		}); err != nil {
			t.Fatalf("read queued publication task: %v", err)
		}
		if task.Successor != nil || task.ProducingInvocationID != feedbackID ||
			task.PublicationID != domain.ProductionPublicationInvocationID(f.run.ID) ||
			task.VerificationID != productionVerificationInvocationIDForProducer(f.run.ID, feedbackID) {
			t.Fatalf("queued task = %#v", task)
		}
	})

	t.Run("attended_records_export_only", func(t *testing.T) {
		t.Parallel()
		f, feedbackID, admission, publication, profile := setupPrePublicationFeedbackEngineFixture(
			t, domain.ModeAttendedDev, "engine-pre-pub-attended",
		)
		exported, replay := buildPrePublicationFeedbackExportAndReplay(
			t, f.store, f.run.ID, admission, publication, profile, strings.Repeat("b", 40), f.now.UTC(),
		)
		if err := RecordExecutionExport(t.Context(), f.store, exported, replay, nil, nil); err != nil {
			t.Fatalf("attended RecordExecutionExport: %v", err)
		}
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			if _, err := tx.GetExecutionExportRecord(t.Context(), feedbackID); err != nil {
				return err
			}
			return requireNoPublicationTask(t.Context(), t, tx)
		}); err != nil {
			t.Fatalf("verify attended export-only: %v", err)
		}
	})

	t.Run("conflicting_second_export_fails_closed", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f, feedbackID, admission, publication, profile := setupPrePublicationFeedbackEngineFixture(
			t, domain.ModeUnattended, "engine-pre-pub-conflict",
		)
		exported, replay := buildPrePublicationFeedbackExportAndReplay(
			t, f.store, f.run.ID, admission, publication, profile, strings.Repeat("c", 40), f.now.UTC(),
		)
		otherHead := strings.Repeat("d", 40)
		otherExport, otherReplay := buildPrePublicationFeedbackExportAndReplay(
			t, f.store, f.run.ID, admission, publication, profile, otherHead, f.now.Add(time.Minute).UTC(),
		)
		existingTask := productionPublicationTask{
			Version: productionPublicationTaskVersion, RunID: f.run.ID, ProjectID: f.run.ProjectID,
			ProducingInvocationID: feedbackID,
			VerificationID:        productionVerificationInvocationIDForProducer(f.run.ID, feedbackID),
			PublicationID:         domain.ProductionPublicationInvocationID(f.run.ID),
			HeadSHA:               otherExport.HeadSHA, Artifacts: []domain.Digest{},
			Replay: otherReplay, Publication: publication,
			Summary: "Imported candidate " + otherExport.HeadSHA + " over base " + otherExport.ObservedBaseSHA + ".",
		}
		existingPayload, err := json.Marshal(existingTask)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
			_, _, err := tx.EnqueueOutbox(
				ctx, productionPublicationTaskKey(f.run.ID), KindProductionPublicationRequested, existingPayload,
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := RecordExecutionExport(ctx, f.store, exported, replay, nil, nil); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("conflicting second pre-PR export = %v, want ErrImmutableTransition", err)
		}
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			_, err := tx.GetExecutionExportRecord(ctx, feedbackID)
			return err
		}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("conflicting export was not rolled back: %v", err)
		}
	})
}

func TestPrePublicationFeedbackAuthenticateTaskSuccessorFailClosed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f, feedbackID, admission, publication, profile := setupPrePublicationFeedbackEngineFixture(
		t, domain.ModeUnattended, "engine-pre-pub-auth-gate",
	)
	exported, replay := buildPrePublicationFeedbackExportAndReplay(
		t, f.store, f.run.ID, admission, publication, profile, strings.Repeat("f", 40), f.now.UTC(),
	)
	if err := RecordExecutionExport(ctx, f.store, exported, replay, nil, nil); err != nil {
		t.Fatalf("RecordExecutionExport: %v", err)
	}
	var task productionPublicationTask
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, productionPublicationTaskKey(f.run.ID))
		if err != nil {
			return err
		}
		task, err = decodeProductionPublicationTask(entry)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		return authenticateTaskSuccessor(ctx, tx, task)
	}); err != nil {
		t.Fatalf("authentic pre-PR feedback task rejected: %v", err)
	}
	mismatched := task
	mismatched.Publication.Title = "tampered title"
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		return authenticateTaskSuccessor(ctx, tx, mismatched)
	}); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("mismatched publication = %v, want ErrParentKeyMismatch", err)
	}

	readyItemID := domain.ProductionReadyItemID(f.run.ID)
	readyItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: readyItemID, ProjectID: f.run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(f.run.ID), RunID: &f.run.ID},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason: "ready", RequestedDecision: []domain.Action{domain.ActionReturnToAgent},
		PRReference: &domain.PRReference{Repo: admission.Base.Repo, Number: 17},
		PRHeadSHA:   task.HeadSHA,
		AgentClaims: []domain.AgentClaim{summaryClaimFixture(feedbackID, "Ready.")},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
		Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	publicationInvocationID := domain.ProductionPublicationInvocationID(f.run.ID)
	identity := digestProductionBytes([]byte("pr-binding"))
	intent := publicationrecord.Intent{
		FormatVersion:         publicationrecord.IntentFormatCurrent,
		Identity:              identity,
		InvocationID:          publicationInvocationID,
		Branch:                "feat/pre-pub-auth",
		Repo:                  admission.Base.Repo,
		BaseRef:               admission.Base.BaseRef,
		SourceHeadSHA:         task.HeadSHA,
		AuthorizationID:       digestProductionBytes([]byte("auth-id")),
		ProducingInvocationID: feedbackID,
		ReservationRunID:      f.run.ID,
	}
	intentPayload, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	outcomePayload, err := json.Marshal(publicationrecord.Outcome{
		Identity: identity, Repo: admission.Base.Repo, BaseRef: admission.Base.BaseRef,
		HeadSHA: task.HeadSHA, Branch: publicationrecord.ExpectedBranch(intent),
		PRNumber: 17, EvidenceEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	intentKey := "publish/" + string(publicationInvocationID) + "/publish.publication"
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.MarkOutboxDispatched(ctx, productionPublicationTaskKey(f.run.ID)); err != nil {
			return err
		}
		res, err := tx.GetOutbox(ctx, intentKey)
		if err != nil {
			return err
		}
		if _, promoted, err := tx.PromoteOutbox(
			ctx, intentKey, res.Kind, "publish.publication", res.Payload, intentPayload,
		); err != nil || !promoted {
			return errors.Join(err, errors.New("promote publication reservation failed"))
		}
		if err := tx.MarkOutboxDispatched(ctx, intentKey); err != nil {
			return err
		}
		if _, _, err := tx.RecordInbox(ctx, "publish.outcome/"+string(identity), "publish.outcome", outcomePayload); err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, readyItem); err != nil {
			return err
		}
		return tx.RecordReadyItemPRBinding(ctx, domain.ReadyItemPRBinding{
			ItemID: readyItemID, RunID: f.run.ID, ProducingInvocationID: feedbackID,
			PublicationInvocationID: publicationInvocationID,
			PublicationIdentity:     identity,
			Repo:                    admission.Base.Repo, RepositoryID: admission.Base.RepositoryID,
			PRNumber: 17, BaseRef: admission.Base.BaseRef,
			HeadSHA: task.HeadSHA, RecordedAt: f.now.UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := f.signet.GetAttentionItem(ctx, readyItemID)
	if err != nil {
		t.Fatal(err)
	}
	const returnCmd = "return-after-pr"
	submitResult, err := f.signet.Submit(ctx, signet.ClientCommand{
		CommandID: returnCmd, DeviceID: "device-1", ExpectedEntityVersion: snap.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: readyItemID, Action: domain.ActionReturnToAgent,
			ItemVersion: snap.Item.ItemVersion, PRHeadSHA: snap.Item.PRHeadSHA,
			ArtifactDigests: snap.Item.ArtifactDigests, Message: "Adjust the error message.",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var (
		supersededItem domain.AttentionItem
		currentRun     domain.Run
		sourceInv      domain.AgentInvocation
	)
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if supersededItem, err = tx.GetAttentionItem(ctx, readyItemID); err != nil {
			return err
		}
		if currentRun, err = tx.GetRun(ctx, f.run.ID); err != nil {
			return err
		}
		sourceInv, err = tx.GetAgentInvocation(ctx, productionInvocationID(f.run.ID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	created, err := f.engine.persistImplementationFeedback(
		ctx, supersededItem, submitResult.Record, currentRun, sourceInv,
		feedbackID, admission.Base.BaseSHA, task.HeadSHA, []byte("diff --git a/README.md b/README.md\n"),
	)
	if err != nil || !created {
		t.Fatalf("persistImplementationFeedback = %t, %v", created, err)
	}
	postPRFeedback := operatorFeedbackInvocationID(returnCmd)
	masquerade := task
	masquerade.Successor = nil
	masquerade.ProducingInvocationID = postPRFeedback
	masquerade.VerificationID = productionVerificationInvocationIDForProducer(f.run.ID, postPRFeedback)
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		return authenticateTaskSuccessor(ctx, tx, masquerade)
	}); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("post-PR feedback masquerading with Successor == nil = %v, want ErrParentKeyMismatch", err)
	}

	remediationID := remediationInvocationID(f.run.ID, 1)
	remediationStage := remediationStageID(f.run.ID, 1)
	var rootInv domain.AgentInvocation
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		rootInv, err = tx.GetAgentInvocation(ctx, productionInvocationID(f.run.ID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	remediationInput := testSpecificationArtifact(
		t, remediationInputArtifactID(f.run.ID, 1), domain.ArtifactKindEvidence,
		digestProductionBytes([]byte("remediation-input")), domain.ProducerDaemon, ProductionReviewInvocationID(f.run.ID, 1),
	)
	remediationInv, err := domain.NewAgentInvocation(
		remediationID, []domain.ArtifactID{rootInv.InputIDs[0], remediationInput.ID}, nil, 0,
	)
	if err != nil {
		t.Fatal(err)
	}
	remediationInputDigest, err := remediationInv.ComputeInputDigest()
	if err != nil {
		t.Fatal(err)
	}
	ceiling, _ := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	identityID := domain.AuthIdentityID("auth-1")
	remediationAdmission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: remediationID, RunID: f.run.ID, StageID: remediationStage, AttemptID: attemptIDFor(remediationID),
		Backend: string(domain.BackendFreshVMReadOnlyVolumeHandoff), BackendConfigurationDigest: unattendedConfigDigest,
		Capabilities: ceiling, OperatingMode: domain.ModeUnattended, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: domain.EgressProviderOnly, ImageRef: admission.ImageRef,
		SpecDigest: f.run.SpecDigest, PolicyDigest: f.run.PolicyDigest, InputDigest: remediationInputDigest,
		Base: admission.Base, Workspace: "workspace-1", AuthIdentityID: &identityID,
		TrustProfileDigest: admission.TrustProfileDigest, AdmittedAt: f.now.UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	blockedDigest := digestProductionBytes(f.blockedRaw)
	f.driver.Script(remediationID, execfake.StageScript{
		Outcome: execfake.OutcomeBlocked,
		Result:  exec.StageResult{Artifacts: []domain.Digest{blockedDigest}, Summary: f.blocked.Decisions[0].Question},
	})
	if err := f.driver.Start(ctx, remediationID, exec.StartSpecFromAdmission(remediationAdmission)); err != nil {
		t.Fatal(err)
	}
	remClaim := domain.AgentClaim{
		Label: export.BlockedEvidenceLabel, Artifact: domain.ArtifactID("blocked-" + remediationID),
		Digest: blockedDigest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: remediationID,
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: int64(len(f.blockedRaw)),
			CreatedAt: f.now.UTC(), Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
		},
	}
	remArtMeta := remClaim.Metadata
	remArtMeta.Source = domain.EvidenceSourceRun
	remArt, err := domain.NewArtifact(domain.ArtifactInput{
		ID: remClaim.Artifact, Type: domain.ArtifactKindEvidence, Digest: remClaim.Digest,
		Provenance: remClaim.Provenance, Metadata: remArtMeta,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var updatedRun domain.Run
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		updated, err := tx.GetRun(ctx, f.run.ID)
		if err != nil {
			return err
		}
		updated.Stages = append(updated.Stages, domain.Stage{
			ID: remediationStage, RunID: f.run.ID, Name: productionStageName,
			Attempts: []domain.Attempt{{
				ID: attemptIDFor(remediationID), StageID: remediationStage, Number: 1, InvocationID: remediationID,
			}},
		})
		if err := tx.PutRun(ctx, updated); err != nil {
			return err
		}
		updatedRun = updated
		if err := tx.PutArtifact(ctx, remediationInput); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, remediationInv); err != nil {
			return err
		}
		if err := tx.RecordExecutionAdmission(ctx, remediationAdmission); err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, remArt); err != nil {
			return err
		}
		return tx.PutAgentClaims(ctx, remediationID, []domain.AgentClaim{remClaim})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.acceptProductionAttempt(
		ctx, updatedRun, updatedRun.Stages[len(updatedRun.Stages)-1].Attempts[0],
	); err != nil {
		t.Fatalf("accept blocked remediation: %v", err)
	}
	remQuestionID := productionQuestionItemID(remediationID)
	remSnap, err := f.signet.GetAttentionItem(ctx, remQuestionID)
	if err != nil {
		t.Fatal(err)
	}
	const remAnswerCmd = "answer-remediation-question"
	route := domain.AnswerRouteRetryImplementation
	if _, err := f.signet.Submit(ctx, signet.ClientCommand{
		CommandID: remAnswerCmd, DeviceID: "device-1", ExpectedEntityVersion: remSnap.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: remQuestionID, Action: domain.ActionAnswerAndRetry,
			ItemVersion: remSnap.Item.ItemVersion, ArtifactDigests: remSnap.Item.ArtifactDigests,
			Message: "Answer remediation question.", AnswerRoute: &route,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if created, err := f.engine.reconcileOperatorFeedback(ctx); err != nil || created != 1 {
		t.Fatalf("remediation question reconcileOperatorFeedback = %d, %v", created, err)
	}
	remFeedback := operatorFeedbackInvocationID(remAnswerCmd)
	remTask := task
	remTask.Successor = nil
	remTask.ProducingInvocationID = remFeedback
	remTask.VerificationID = productionVerificationInvocationIDForProducer(f.run.ID, remFeedback)
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		return authenticateTaskSuccessor(ctx, tx, remTask)
	}); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("remediation-descended feedback accepted as pre-PR producer: %v, want ErrParentKeyMismatch", err)
	}
}

func TestAcceptProductionAttemptRefusesUnattendedFeedbackWithoutPublicationTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f, feedbackID, _, _, _ := setupPrePublicationFeedbackEngineFixture(
		t, domain.ModeUnattended, "engine-pre-pub-missing-task",
	)
	f.driver.Script(feedbackID, execfake.StageScript{
		Outcome: execfake.OutcomeComplete,
		Result:  exec.StageResult{HeadSHA: strings.Repeat("9", 40), Summary: "Completed without export."},
	})
	var admission domain.ExecutionAdmission
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, feedbackID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.driver.Start(ctx, feedbackID, exec.StartSpecFromAdmission(admission)); err != nil {
		t.Fatal(err)
	}
	stage, ok := findOperatorFeedbackStage(f.run, feedbackID)
	if !ok || len(stage.Attempts) != 1 {
		t.Fatalf("feedback stage = %#v, %t", stage, ok)
	}
	_, err := f.engine.acceptProductionAttempt(ctx, f.run, stage.Attempts[0])
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("acceptProductionAttempt without atomic publication task = %v, want ErrParentKeyMismatch", err)
	}
}

func TestBlockedImplementationAnswerRevisesSpecification(t *testing.T) {
	t.Parallel()
	f := newBlockedImplementationCampaignFixture(t, domain.BlockedKindOwnerDecision, decisionsFixture()[0].Question)
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertQuestion(t)
	blockedRunID := f.run.ID
	blockedSpecBefore := f.run.SpecDigest
	blockedSpecRunID, err := SpecificationRunIDForImplementation("implementation-run")
	if err != nil {
		t.Fatal(err)
	}

	var (
		blockedMarker store.QueueEntry
		blockedTask   domain.TaskID
	)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		blockedMarker, err = tx.GetOutbox(t.Context(), string(specificationInvocationID(blockedSpecRunID, 1)))
		if err != nil {
			return err
		}
		run, err := tx.GetRun(t.Context(), blockedRunID)
		if err != nil {
			return err
		}
		blockedTask = run.TaskID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	blockedRequest, err := decodeSpecificationRequest(blockedMarker)
	if err != nil {
		t.Fatal(err)
	}
	sourceID := blockedRequest.InputArtifactIDs[0]
	oldCampaign, err := ProductionCampaignIDForImplementation("implementation-run")
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := f.signet.GetAttentionItem(t.Context(), f.questionID())
	if err != nil {
		t.Fatal(err)
	}
	route := domain.AnswerRouteReviseSpecification
	const answer = "Narrow the scope to the current adapter only."
	const commandID = "answer-revise"
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: f.questionID(), Action: domain.ActionAnswerAndRetry,
			ItemVersion: snapshot.Item.ItemVersion, ArtifactDigests: snapshot.Item.ArtifactDigests,
			Message: answer, AnswerRoute: &route,
		},
	}); err != nil {
		t.Fatal(err)
	}
	created, err := f.engine.reconcileOperatorFeedback(t.Context())
	if err != nil || created != 1 {
		t.Fatalf("reconcileOperatorFeedback = %d, %v", created, err)
	}

	newImpl := derivedRevisionImplementationRunID(commandID)
	newSpec, err := SpecificationRunIDForImplementation(newImpl)
	if err != nil {
		t.Fatal(err)
	}
	newCampaign, err := ProductionCampaignIDForImplementation(newImpl)
	if err != nil {
		t.Fatal(err)
	}
	feedbackID := domain.ArtifactID("spec-feedback-" + commandID)
	priorSpecID := domain.ArtifactID("spec-implementation-run-1")

	var (
		revisionMarker store.QueueEntry
		attempt        domain.ProductionAttempt
		feedback       domain.Artifact
		task           domain.Task
		blockedRun     domain.Run
	)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		if revisionMarker, err = tx.GetOutbox(t.Context(), string(specificationInvocationID(newSpec, 2))); err != nil {
			return err
		}
		if attempt, err = tx.GetProductionAttempt(t.Context(), newCampaign, 1); err != nil {
			return err
		}
		if feedback, err = tx.GetArtifact(t.Context(), feedbackID); err != nil {
			return err
		}
		if task, err = tx.GetTask(t.Context(), blockedTask); err != nil {
			return err
		}
		blockedRun, err = tx.GetRun(t.Context(), blockedRunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var (
		reverseSpec domain.RunID
		revised     bool
	)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		reverseSpec, revised, err = tx.RevisionSpecificationRunFor(t.Context(), blockedRunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !revised || reverseSpec != newSpec {
		t.Fatalf("revision specification for blocked run = %q, %t, want %q", reverseSpec, revised, newSpec)
	}

	if attempt.RevisesRunID == nil || *attempt.RevisesRunID != blockedRunID ||
		attempt.RevisionCommandID == nil || *attempt.RevisionCommandID != commandID ||
		attempt.SpecificationRunID != newSpec || attempt.ImplementationRunID != newImpl ||
		attempt.Kind != domain.ProductionAttemptInitial {
		t.Fatalf("revision attempt = %#v", attempt)
	}
	request, err := decodeSpecificationRequest(revisionMarker)
	if err != nil {
		t.Fatal(err)
	}
	if request.Iteration != 2 || request.FirstIteration != 2 || request.CampaignID != newCampaign ||
		request.PriorSpecArtifactID == nil || *request.PriorSpecArtifactID != priorSpecID ||
		!slices.Equal(request.FeedbackArtifactIDs, []domain.ArtifactID{feedbackID}) ||
		!slices.Equal(request.InputArtifactIDs, []domain.ArtifactID{sourceID, priorSpecID, feedbackID}) {
		t.Fatalf("revision request = %#v", request)
	}
	if feedback.Type != domain.ArtifactKindResearch || feedback.Provenance.ProducerClass != domain.ProducerDaemon {
		t.Fatalf("feedback artifact = %#v", feedback)
	}
	if !slices.Equal(task.CampaignIDs, []domain.CampaignID{oldCampaign, newCampaign}) {
		t.Fatalf("task campaigns = %v, want [%s %s]", task.CampaignIDs, oldCampaign, newCampaign)
	}
	if blockedRun.SpecDigest != blockedSpecBefore || len(blockedRun.Stages) != len(f.run.Stages) {
		t.Fatalf("blocked run changed: spec %s, stages %d", blockedRun.SpecDigest, len(blockedRun.Stages))
	}
	if replay, err := f.engine.reconcileOperatorFeedback(t.Context()); err != nil || replay != 0 {
		t.Fatalf("replayed revision reconciliation = %d, %v", replay, err)
	}

	if err := specifyfake.Script(f.driver, specificationInvocationID(newSpec, 2), 0, 0,
		specify.Output{Specification: &specify.Specification{
			Summary: "The revised implementation plan is ready.",
			Body:    "# Specification\n\nImplement the narrowed workflow.",
			Addressals: []specify.Addressal{
				{CommentID: commandID, Response: "Narrowed the scope to the current adapter per the answer."},
			},
		}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("revision reconcile: %v", err)
	}
	var newImplRun domain.Run
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		newImplRun, err = tx.GetRun(t.Context(), newImpl)
		return err
	}); err != nil {
		t.Fatalf("revised specification did not start a new implementation run: %v", err)
	}
	if newImplRun.CampaignID != newCampaign || newImplRun.AttemptNumber != 1 {
		t.Fatalf("new implementation run campaign = %s/%d, want %s/1",
			newImplRun.CampaignID, newImplRun.AttemptNumber, newCampaign)
	}
	if _, ok := findProductionStage(newImplRun); !ok {
		t.Fatalf("new implementation run has no production stage: %+v", newImplRun.Stages)
	}
	requireAttemptPurposes(t, f.store, newSpec, domain.AttemptPurposeRevision)
	requireAttemptPurposes(t, f.store, blockedRunID, "")
}

func TestRevisionAnswerOnAnAbandonedTaskStartsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(*testing.T, *store.Store, domain.Run)
	}{
		{name: "closed", end: func(t *testing.T, st *store.Store, run domain.Run) {
			closeWorkflowForTest(t, st, run.ID, true)
		}},
		{name: "abandoned before its closure commits", end: func(t *testing.T, st *store.Store, run domain.Run) {
			if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
				_, err := tx.AbandonTask(t.Context(), run.TaskID, time.Now().UTC())
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newBlockedImplementationCampaignFixture(t, domain.BlockedKindOwnerDecision, decisionsFixture()[0].Question)
			if _, err := f.engine.Reconcile(t.Context()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			f.assertQuestion(t)
			snapshot, err := f.signet.GetAttentionItem(t.Context(), f.questionID())
			if err != nil {
				t.Fatal(err)
			}
			route := domain.AnswerRouteReviseSpecification
			const commandID = "answer-revise"
			submitted, err := f.signet.Submit(t.Context(), signet.ClientCommand{
				CommandID: commandID, DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
				Payload: signet.DecisionPayload{
					ItemID: f.questionID(), Action: domain.ActionAnswerAndRetry,
					ItemVersion: snapshot.Item.ItemVersion, ArtifactDigests: snapshot.Item.ArtifactDigests,
					Message: "Narrow the scope to the current adapter only.", AnswerRoute: &route,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			var blocked domain.Run
			var item domain.AttentionItem
			if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
				var err error
				if blocked, err = tx.GetRun(t.Context(), f.run.ID); err != nil {
					return err
				}
				item, err = tx.GetAttentionItemRecord(t.Context(), f.questionID())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			tc.end(t, f.store, blocked)
			if created, err := f.engine.enqueueSpecificationRevisionCampaign(
				t.Context(), blocked, item, submitted.Record,
			); err != nil || created {
				t.Fatalf("enqueueSpecificationRevisionCampaign = %t, %v", created, err)
			}
			for range 2 {
				if created, err := f.engine.reconcileOperatorFeedback(t.Context()); err != nil || created != 0 {
					t.Fatalf("reconcileOperatorFeedback = %d, %v", created, err)
				}
			}
			revisionRunID, err := SpecificationRunIDForImplementation(derivedRevisionImplementationRunID(commandID))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
				_, err := tx.GetRun(t.Context(), revisionRunID)
				return err
			}); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("abandoned task revision run = %v, want ErrNotFound", err)
			}
		})
	}
}

type substitutedBlobArtifacts struct {
	ArtifactStore
	body []byte
}

func (s substitutedBlobArtifacts) Open(domain.Digest) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.body)), nil
}

func TestReadBoundedArtifactBlobRefusesBytesThatMissTheirDigest(t *testing.T) {
	t.Parallel()
	body := []byte("stored blocked outcome")
	digest := domain.Digest(contentaddr.Sum(body))
	if got, err := readBoundedArtifactBlob(substitutedBlobArtifacts{body: body}, digest, 1<<10); err != nil ||
		!bytes.Equal(got, body) {
		t.Fatalf("matching blob = %q, %v", got, err)
	}
	if got, err := readBoundedArtifactBlob(
		substitutedBlobArtifacts{body: []byte("substituted outcome")}, digest, 1<<10); err == nil {
		t.Fatalf("substituted blob = %q, want a digest refusal", got)
	}
	if got, err := readBoundedArtifactBlob(
		substitutedBlobArtifacts{body: body}, digest, int64(len(body)-1)); err == nil {
		t.Fatalf("blob over its bound = %q, want a size refusal", got)
	}
}
