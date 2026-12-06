package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
)

const (
	revisionSourceCommandID = "cmd-answer-revise"
	revisionSourceApproved  = domain.Digest("sha256:approved-specification")
)

type revisionSourceAnswer struct {
	action           domain.Action
	route            *domain.AnswerRoute
	leaveOpen        bool
	bumpBeforeAnswer bool
	conclusion       domain.ItemStatus
	undecided        bool
}

func reviseSpecificationAnswer() revisionSourceAnswer {
	route := domain.AnswerRouteReviseSpecification
	return revisionSourceAnswer{action: domain.ActionAnswerAndRetry, route: &route}
}

type revisionSourceFixture struct {
	st       *Store
	revision domain.ProductionAttempt
	source   domain.Artifact
	prior    domain.Artifact
	feedback domain.Artifact
}

func revisionSourceArtifact(
	t *testing.T, id domain.ArtifactID, kind domain.ArtifactKind, digest domain.Digest, provenance domain.Provenance,
) domain.Artifact {
	t.Helper()
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: id, Type: kind, Digest: digest, Provenance: provenance, Metadata: runMeta(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func answerRevisionSourceQuestion(t *testing.T, st *Store, item domain.AttentionItem, answer revisionSourceAnswer) {
	t.Helper()
	ctx := context.Background()
	command := domain.Command{
		CommandID: revisionSourceCommandID, DeviceID: "device-1", ItemID: item.ID, ItemVersion: item.ItemVersion,
		PRHeadSHA: item.PRHeadSHA, ArtifactDigests: item.ArtifactDigests, Action: answer.action,
		Message: "Narrow the scope.", AnswerRoute: answer.route,
	}
	if answer.action == domain.ActionStop {
		command.Message = ""
	}
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutCommand(ctx, command) }); err != nil {
		t.Fatalf("put command: %v", err)
	}
	if answer.bumpBeforeAnswer {
		item.ItemVersion++
		putItem(t, ctx, st, &item)
	}
	if answer.leaveOpen {
		return
	}
	decidedAt := time.Date(2026, 9, 2, 21, 0, 0, 0, time.UTC)
	item.Status = domain.StatusSuperseded
	if answer.conclusion != "" {
		item.Status = answer.conclusion
	}
	item.ItemVersion++
	if !answer.undecided {
		item.DecidedAt = &decidedAt
	}
	item = domaintest.MustConclude(item)
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, item) }); err != nil {
		t.Fatalf("supersede question: %v", err)
	}
}

func seedRevisionSource(t *testing.T, answer revisionSourceAnswer) revisionSourceFixture {
	t.Helper()
	ctx := context.Background()
	st, item := authenticatedAgentQuestionFixture(t)
	putItem(t, ctx, st, &item)
	answerRevisionSourceQuestion(t, st, item, answer)

	revised := testInitialProductionAttempt()
	source := revisionSourceArtifact(t, "source", domain.ArtifactKindSpecification, revised.SourceDigest, domain.Provenance{
		ProducerClass: domain.ProducerAgent, ProducerInvocationID: "source-input",
		HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
	})
	revisedMarker, err := json.Marshal(map[string]any{
		"specification_run_id": revised.SpecificationRunID, "implementation_run_id": revised.ImplementationRunID,
		"campaign_id": revised.CampaignID, "attempt_number": 1,
		"publication_digest": revised.PublicationDigest, "input_artifact_ids": []domain.ArtifactID{source.ID},
		"invocation_id": domain.SpecificationInvocationID(revised.SpecificationRunID, 1), "iteration": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	blocked := domain.ObservedStatusBlocked
	invocation := domain.InvocationID("inv-1")
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutArtifact(ctx, source); err != nil {
			return err
		}
		if _, _, err := tx.RecordDispatchedOutbox(ctx,
			string(domain.SpecificationInvocationID(revised.SpecificationRunID, 1)),
			string(domain.SpecificationInvocationRequestedKind), revisedMarker); err != nil {
			return err
		}
		if err := tx.PutProductionAttempt(ctx, revised); err != nil {
			return err
		}
		if _, err := tx.ApproveProductionAttempt(ctx, revised.CampaignID, 1, revisionSourceApproved); err != nil {
			return err
		}
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: revised.ImplementationRunID, Kind: domain.MilestoneTerminalRecorded,
			InvocationID: &invocation, Terminal: &blocked, RecordedAt: time.Date(2026, 9, 2, 20, 30, 0, 0, time.UTC),
		})
	}); err != nil {
		t.Fatalf("seed revised campaign: %v", err)
	}

	implRun := domain.RunID("run-rev")
	revisesRunID := revised.ImplementationRunID
	commandID := revisionSourceCommandID
	revision := domain.ProductionAttempt{
		CampaignID: derivedInitialCampaignID(implRun), AttemptNumber: 1, Kind: domain.ProductionAttemptInitial,
		SourceDigest: revised.SourceDigest, PublicationDigest: revised.PublicationDigest,
		SpecificationRunID:  domain.SpecificationRunIDForImplementation(implRun),
		ImplementationRunID: implRun,
		RevisesRunID:        &revisesRunID, RevisionCommandID: &commandID,
	}
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutProductionAttempt(ctx, revision) }); err != nil {
		t.Fatalf("seed revision attempt: %v", err)
	}
	return revisionSourceFixture{
		st: st, revision: revision, source: source,
		prior: revisionSourceArtifact(t, "spec-run-1-1", domain.ArtifactKindSpecification, revisionSourceApproved,
			domain.Provenance{
				ProducerClass:        domain.ProducerAgent,
				ProducerInvocationID: domain.SpecificationInvocationID(revised.SpecificationRunID, 1),
				HeadBinding:          domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
			}),
		feedback: revisionSourceArtifact(t, domain.SpecificationFeedbackArtifactID(commandID), domain.ArtifactKindResearch,
			"sha256:feedback", revisionFeedbackProvenance(revision)),
	}
}

func revisionFeedbackProvenance(revision domain.ProductionAttempt) domain.Provenance {
	return domain.Provenance{
		ProducerClass:        domain.ProducerDaemon,
		ProducerInvocationID: domain.SpecificationInvocationID(revision.SpecificationRunID, 2),
		HeadBinding:          domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
	}
}

func (f revisionSourceFixture) marker() map[string]any {
	return map[string]any{
		"specification_run_id": f.revision.SpecificationRunID, "implementation_run_id": f.revision.ImplementationRunID,
		"campaign_id": f.revision.CampaignID, "attempt_number": 1,
		"publication_digest":     f.revision.PublicationDigest,
		"input_artifact_ids":     []domain.ArtifactID{f.source.ID, f.prior.ID, f.feedback.ID},
		"prior_spec_artifact_id": f.prior.ID, "feedback_artifact_ids": []domain.ArtifactID{f.feedback.ID},
		"invocation_id": domain.SpecificationInvocationID(f.revision.SpecificationRunID, 2), "iteration": 2,
	}
}

func (f revisionSourceFixture) dispatchAndRead(t *testing.T, marker map[string]any, artifacts ...domain.Artifact) error {
	t.Helper()
	ctx := context.Background()
	payload, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		for _, artifact := range artifacts {
			if err := tx.PutArtifact(ctx, artifact); err != nil {
				return err
			}
		}
		_, _, err := tx.RecordDispatchedOutbox(ctx,
			string(domain.SpecificationInvocationID(f.revision.SpecificationRunID, 2)),
			string(domain.SpecificationInvocationRequestedKind), payload)
		return err
	}); err != nil {
		t.Fatalf("dispatch revision: %v", err)
	}
	return f.st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetProductionAttempt(ctx, f.revision.CampaignID, 1)
		return err
	})
}

func (f revisionSourceFixture) dispatchTrueAndRead(t *testing.T) error {
	t.Helper()
	return f.dispatchAndRead(t, f.marker(), f.prior, f.feedback)
}

func requireRevisionSourceRefused(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("read = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}

func TestRevisionAttemptSourceBindsEachSeededInputToItsEvidence(t *testing.T) {
	t.Parallel()
	t.Run("the seeded source, prior specification, and answer feedback", func(t *testing.T) {
		t.Parallel()
		f := seedRevisionSource(t, reviseSpecificationAnswer())
		if err := f.dispatchTrueAndRead(t); err != nil {
			t.Fatalf("read = %v", err)
		}
	})
	for name, field := range map[string]string{
		"a feedback list naming another command's feedback": "feedback_artifact_ids",
		"a third input naming another command's feedback":   "input_artifact_ids",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedRevisionSource(t, reviseSpecificationAnswer())
			other := revisionSourceArtifact(t, domain.SpecificationFeedbackArtifactID("cmd-other"), domain.ArtifactKindResearch,
				"sha256:feedback", revisionFeedbackProvenance(f.revision))
			marker := f.marker()
			if field == "input_artifact_ids" {
				marker[field] = []domain.ArtifactID{f.source.ID, f.prior.ID, other.ID}
			} else {
				marker[field] = []domain.ArtifactID{other.ID}
			}
			requireRevisionSourceRefused(t, f.dispatchAndRead(t, marker, f.prior, f.feedback, other))
		})
	}
	t.Run("a prior specification the revised campaign did not approve", func(t *testing.T) {
		t.Parallel()
		f := seedRevisionSource(t, reviseSpecificationAnswer())
		other := revisionSourceArtifact(t, "spec-other", domain.ArtifactKindSpecification, "sha256:other-specification",
			f.prior.Provenance)
		marker := f.marker()
		marker["input_artifact_ids"] = []domain.ArtifactID{f.source.ID, other.ID, f.feedback.ID}
		marker["prior_spec_artifact_id"] = other.ID
		requireRevisionSourceRefused(t, f.dispatchAndRead(t, marker, other, f.feedback))
	})
	t.Run("a prior input that is not a specification", func(t *testing.T) {
		t.Parallel()
		f := seedRevisionSource(t, reviseSpecificationAnswer())
		other := revisionSourceArtifact(t, "research-approved", domain.ArtifactKindResearch, revisionSourceApproved,
			f.prior.Provenance)
		marker := f.marker()
		marker["input_artifact_ids"] = []domain.ArtifactID{f.source.ID, other.ID, f.feedback.ID}
		marker["prior_spec_artifact_id"] = other.ID
		requireRevisionSourceRefused(t, f.dispatchAndRead(t, marker, other, f.feedback))
	})
	t.Run("a source whose digest is not the attempt's", func(t *testing.T) {
		t.Parallel()
		f := seedRevisionSource(t, reviseSpecificationAnswer())
		other := revisionSourceArtifact(t, "source-other", domain.ArtifactKindSpecification, "sha256:other-source",
			f.source.Provenance)
		marker := f.marker()
		marker["input_artifact_ids"] = []domain.ArtifactID{other.ID, f.prior.ID, f.feedback.ID}
		requireRevisionSourceRefused(t, f.dispatchAndRead(t, marker, other, f.prior, f.feedback))
	})
	t.Run("a second input that is not the prior specification", func(t *testing.T) {
		t.Parallel()
		f := seedRevisionSource(t, reviseSpecificationAnswer())
		marker := f.marker()
		marker["input_artifact_ids"] = []domain.ArtifactID{f.source.ID, f.source.ID, f.feedback.ID}
		requireRevisionSourceRefused(t, f.dispatchAndRead(t, marker, f.prior, f.feedback))
	})
	t.Run("an input beyond the three seeded", func(t *testing.T) {
		t.Parallel()
		f := seedRevisionSource(t, reviseSpecificationAnswer())
		marker := f.marker()
		marker["input_artifact_ids"] = []domain.ArtifactID{f.source.ID, f.prior.ID, f.feedback.ID, f.source.ID}
		requireRevisionSourceRefused(t, f.dispatchAndRead(t, marker, f.prior, f.feedback))
	})
}

func TestRevisionAttemptSourcePinsTheFeedbackArtifactsDaemonProvenance(t *testing.T) {
	t.Parallel()
	recipe := domain.Digest("sha256:recipe")
	for name, change := range map[string]func(*domain.Provenance){
		"an agent produced it":                         func(p *domain.Provenance) { p.ProducerClass = domain.ProducerAgent },
		"another invocation minted it":                 func(p *domain.Provenance) { p.ProducerInvocationID = "inv-other" },
		"it is bound to a head":                        func(p *domain.Provenance) { p.HeadBinding, p.SourceHeadSHA = domain.HeadBound, "abc123" },
		"it carries a verification recipe":             func(p *domain.Provenance) { p.VerificationRecipeDigest = &recipe },
		"it is classed sensitive":                      func(p *domain.Provenance) { p.SensitivityClass = domain.SensitivitySensitive },
		"it is minted at the revision's first request": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedRevisionSource(t, reviseSpecificationAnswer())
			feedback := f.feedback
			if change == nil {
				if err := f.dispatchTrueAndRead(t); err != nil {
					t.Fatalf("read = %v", err)
				}
				return
			}
			provenance := feedback.Provenance
			change(&provenance)
			feedback = revisionSourceArtifact(t, feedback.ID, feedback.Type, feedback.Digest, provenance)
			requireRevisionSourceRefused(t, f.dispatchAndRead(t, maps.Clone(f.marker()), f.prior, feedback))
		})
	}
}

func TestRevisionAttemptSourceRequiresTheQuestionsSupersedingReviseAnswer(t *testing.T) {
	t.Parallel()
	retry := domain.AnswerRouteRetryImplementation
	revise := domain.AnswerRouteReviseSpecification
	for name, answer := range map[string]revisionSourceAnswer{
		"a stop decision": {action: domain.ActionStop},
		"a stop decision carrying the revise route": {action: domain.ActionStop, route: &revise},
		"a question the daemon superseded":          {action: domain.ActionAnswerAndRetry, route: &revise, undecided: true},
		"a question resolved, not superseded":       {action: domain.ActionAnswerAndRetry, route: &revise, conclusion: domain.StatusResolved},
		"an answer that retries the implementer":    {action: domain.ActionAnswerAndRetry, route: &retry},
		"an answer the question has not taken up":   {action: domain.ActionAnswerAndRetry, route: &revise, leaveOpen: true},
		"an answer to an earlier version":           {action: domain.ActionAnswerAndRetry, route: &revise, bumpBeforeAnswer: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireRevisionSourceRefused(t, seedRevisionSource(t, answer).dispatchTrueAndRead(t))
		})
	}
}

func TestRevisionSpecificationRunForReauthenticatesTheRevisingAttempt(t *testing.T) {
	t.Parallel()
	revise := domain.AnswerRouteReviseSpecification
	for name, answer := range map[string]revisionSourceAnswer{
		"a revise answer": reviseSpecificationAnswer(),
		"a stop decision carrying the revise route": {action: domain.ActionStop, route: &revise},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := seedRevisionSource(t, answer)
			_ = f.dispatchTrueAndRead(t)
			var (
				specRun   domain.RunID
				projected bool
			)
			err := f.st.Read(ctx, func(tx *ReadTx) error {
				var err error
				specRun, projected, err = tx.RevisionSpecificationRunFor(ctx, *f.revision.RevisesRunID)
				return err
			})
			if answer.action == domain.ActionStop {
				if !errors.Is(err, domain.ErrParentKeyMismatch) || projected {
					t.Fatalf("successor of an unauthenticated revision = %q, %t, %v; want %v",
						specRun, projected, err, domain.ErrParentKeyMismatch)
				}
				return
			}
			if err != nil || !projected || specRun != f.revision.SpecificationRunID {
				t.Fatalf("successor = %q, %t, %v; want %q", specRun, projected, err, f.revision.SpecificationRunID)
			}
		})
	}
}
