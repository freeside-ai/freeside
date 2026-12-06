package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestALegacyRunAdoptsTheBaseOfItsEarliestAdmissionNotItsLatest(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	earliest := testTip("1111111111111111111111111111111111111111")
	tip := earliest
	deriveTip(f.engine, &tip)
	first, _, admitted, err := f.engine.admitAttempt(t.Context(), f.binding, f.stage, f.binding.invocation.ID)
	if err != nil || !admitted {
		t.Fatalf("first admit = %t, %v", admitted, err)
	}

	latest := testTip("2222222222222222222222222222222222222222")
	tip = latest
	feedbackID := operatorFeedbackInvocationID("command-1")
	f.engine.productionPublication = &productionPublicationWorkflow{remediationPromptPackage: agentTestDigest("8")}
	feedback := domain.Stage{ID: operatorFeedbackStageID(feedbackID), RunID: f.run.ID, Name: productionStageName}
	moved := f.run
	moved.Base = &latest
	second, _, admitted, err := f.engine.admitAttempt(t.Context(), writerBinding(t, moved, feedbackID), feedback, feedbackID)
	if err != nil || !admitted || second.Base != latest {
		t.Fatalf("second admit = %t, %v at %+v; want admitted at %+v", admitted, err, second.Base, latest)
	}

	legacy := f.run
	implementation := f.stage
	implementation.Attempts = []domain.Attempt{{
		ID: first.AttemptID, StageID: implementation.ID, Number: 1, InvocationID: first.InvocationID,
	}}
	feedback.Attempts = []domain.Attempt{{
		ID: second.AttemptID, StageID: feedback.ID, Number: 1, InvocationID: second.InvocationID,
	}}
	legacy.Stages = []domain.Stage{implementation, feedback}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), legacy); err != nil {
			return err
		}
		if err := tx.RecordExecutionAdmission(t.Context(), first); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(t.Context(), second)
	}); err != nil {
		t.Fatal(err)
	}
	stored := getRun(t, f.store, legacy.ID)
	if stored.Base != nil {
		t.Fatalf("legacy run has base %+v", *stored.Base)
	}
	base, err := runBase(t.Context(), f.store, stored, testTip("3333333333333333333333333333333333333333"))
	if err != nil || base != earliest {
		t.Fatalf("legacy run base = %+v, %v; want its earliest admission's %+v", base, err, earliest)
	}
}

func TestRunBaseRefusesARecordedBaseOfAnotherRepository(t *testing.T) {
	t.Parallel()
	tip := testTip("2222222222222222222222222222222222222222")
	for name, edit := range map[string]func(*domain.BaseRevision){
		"repository":    func(b *domain.BaseRevision) { b.Repo = "owner/other" },
		"repository id": func(b *domain.BaseRevision) { b.RepositoryID = 2 },
		"base ref":      func(b *domain.BaseRevision) { b.BaseRef = "refs/heads/release" },
	} {
		recorded := testTip("1111111111111111111111111111111111111111")
		edit(&recorded)
		_, err := runBase(t.Context(), nil, domain.Run{ID: "run-other", Base: &recorded}, tip)
		if !errors.Is(err, domain.ErrRepositoryIdentityMismatch) {
			t.Errorf("%s differs: %v; want ErrRepositoryIdentityMismatch", name, err)
		}
	}
}
