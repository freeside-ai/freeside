package engine

import (
	"encoding/json"
	"errors"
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

// newBlockedImplementationFixture drives an auto-approved specification into
// an admitted, started implementation attempt whose fake driver ends blocked
// with the given summary, and persists the blocked outcome the way the stage
// driver does: the blob in the artifact store and one freeside.blocked claim
// on the invocation.
func newBlockedImplementationFixture(t *testing.T, kind domain.BlockedKind, summary string) blockedImplementationFixture {
	t.Helper()
	return newBlockedImplementationFixtureWith(t, kind, summary, decisionsFixture())
}

// newBlockedImplementationFixtureWithDecisions builds the fixture over an
// edited decision list, with the terminal summary the driver would derive.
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
	return newBlockedImplementationFixtureCore(t, kind, summary, decisions, false)
}

// newBlockedImplementationCampaignFixture is the campaign variant: the blocked
// implementation run belongs to a §5.12 campaign with a recorded production
// attempt and approved specification, which the specification-revision path
// (#1083) requires. The ordinary variant submits a legacy (campaign-less) run.
func newBlockedImplementationCampaignFixture(
	t *testing.T, kind domain.BlockedKind, summary string,
) blockedImplementationFixture {
	return newBlockedImplementationFixtureCore(t, kind, summary, decisionsFixture(), true)
}

func newBlockedImplementationFixtureCore(
	t *testing.T, kind domain.BlockedKind, summary string, decisions []domain.Decision, campaign bool,
) blockedImplementationFixture {
	t.Helper()
	f := newSpecificationFixture(t, false, 4)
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
	// Pass one accepts the auto-approved specification and submits the
	// implementation run, which creates the invocation row the claim set
	// references.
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
	// An attended engine holds production dispatch, so admit, record, and
	// start the attempt the way dispatchIntent does; the caller's next pass
	// collects the blocked terminal.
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

// submitBlockedCampaign submits the fixture's specification run as attempt 1 of
// a campaign (a resolved policy bound to the derived specification run id plus
// the publication bytes the campaign attempt records), so the resulting
// implementation run carries a production attempt and approved specification.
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

// TestBlockedImplementationTerminalCreatesQuestionWithoutPublication runs one
// blocked kind: the engine carries the kind into the question without
// branching on it.
func TestBlockedImplementationTerminalCreatesQuestionWithoutPublication(t *testing.T) {
	t.Parallel()
	f := newBlockedImplementationFixture(t, domain.BlockedKindOwnerDecision, decisionsFixture()[0].Question)
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertQuestion(t)

	// A replayed pass, including one after a restart, converges without
	// a second item, a changed one, or an implementation restart.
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

// TestBlockedImplementationTerminalWithDriverOutcomeIsStillCollected: the
// real stage driver records the blocked outcome before the engine collects,
// and that record must not suppress the question.
// TestBlockedImplementationTerminalBoundsItsSummary: a long leading question
// reaches the item facts in full while the terminal carries the bounded
// summary every stage result is held to.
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

// TestBlockedImplementationTerminalRejectsMismatchedOutcome: a terminal whose
// summary disagrees with the persisted decisions is refused, and no item or
// publication task appears for it.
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

// TestBlockedImplementationAnswerRetriesImplementer: answer_and_retry routed
// to retry_implementation re-invokes the implementer on the same run with the
// answer as operator feedback, against the unchanged specification digest.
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

// TestBlockedImplementationAnswerRevisesSpecification: answering a blocked
// implementation question with revise_specification files the answer as
// specification feedback and starts a fresh campaign under the same task, at a
// specification run rooted at the revision (iteration 2), linked back to the
// blocked run. The blocked run is untouched and a redelivery converges (#1083).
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

	// Recover the blocked campaign's source and task for later assertions.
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

	// D4 reverse link: the blocked run resolves to the revision specification
	// run that supersedes it (the store half of the superseded_by projection).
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

	// The revision link and campaign identity.
	if attempt.RevisesRunID == nil || *attempt.RevisesRunID != blockedRunID ||
		attempt.RevisionCommandID == nil || *attempt.RevisionCommandID != commandID ||
		attempt.SpecificationRunID != newSpec || attempt.ImplementationRunID != newImpl ||
		attempt.Kind != domain.ProductionAttemptInitial {
		t.Fatalf("revision attempt = %#v", attempt)
	}
	// The seeded first request roots the revision at iteration 2.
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
	// The feedback artifact is daemon-authored and carries the answer.
	if feedback.Type != domain.ArtifactKindResearch || feedback.Provenance.ProducerClass != domain.ProducerDaemon {
		t.Fatalf("feedback artifact = %#v", feedback)
	}
	// The new campaign hangs off the blocked run's task, after the prior one.
	if !slices.Equal(task.CampaignIDs, []domain.CampaignID{oldCampaign, newCampaign}) {
		t.Fatalf("task campaigns = %v, want [%s %s]", task.CampaignIDs, oldCampaign, newCampaign)
	}
	// The blocked run is untouched.
	if blockedRun.SpecDigest != blockedSpecBefore || len(blockedRun.Stages) != len(f.run.Stages) {
		t.Fatalf("blocked run changed: spec %s, stages %d", blockedRun.SpecDigest, len(blockedRun.Stages))
	}
	// A redelivery of the same command converges: no new run, campaign, or attempt.
	if replay, err := f.engine.reconcileOperatorFeedback(t.Context()); err != nil || replay != 0 {
		t.Fatalf("replayed revision reconciliation = %d, %v", replay, err)
	}

	// Drive the revised specification to acceptance: the specifier produces the
	// revised spec at the run's first iteration (2), and the auto-approve
	// reconcile must start a new implementation run under the new campaign. This
	// is the central acceptance criterion; it is unreachable if any root-marker
	// lookup on the acceptance path still assumes iteration 1 (#1083).
	if err := specifyfake.Script(f.driver, specificationInvocationID(newSpec, 2), 0, 0,
		specify.Output{Specification: &specify.Specification{
			Summary: "The revised implementation plan is ready.",
			Body:    "# Specification\n\nImplement the narrowed workflow.",
			// The specifier addresses the operator's answer, whose comment id is
			// the answering command; buildSpecRevision requires the addressal to
			// name a prior comment.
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
	// A revision campaign's first iteration revises the approved
	// specification, so it records as a revision, not a first draft.
	requireAttemptPurposes(t, f.store, newSpec, domain.AttemptPurposeRevision)
	// The blocked implementation's attempt, recorded under the production
	// lane's binding, carries no purpose: only specification attempts do.
	requireAttemptPurposes(t, f.store, blockedRunID, "")
}
