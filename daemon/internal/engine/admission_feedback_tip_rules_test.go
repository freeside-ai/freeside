package engine

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func TestAQuestionAnsweredBeforePublicationKeepsTheDerivedBase(t *testing.T) {
	t.Parallel()
	f := newBlockedImplementationFixture(t, domain.BlockedKindOwnerDecision, decisionsFixture()[0].Question)
	f.engine.productionPublication = &productionPublicationWorkflow{
		store: f.store, attention: f.signet, artifacts: f.blobs,
		now: func() time.Time { return *f.now },
	}
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	snapshot, err := f.signet.GetAttentionItem(t.Context(), f.questionID())
	if err != nil {
		t.Fatal(err)
	}
	route := domain.AnswerRouteRetryImplementation
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: "answer-before-publication", DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: f.questionID(), Action: domain.ActionAnswerAndRetry,
			ItemVersion: snapshot.Item.ItemVersion, ArtifactDigests: snapshot.Item.ArtifactDigests,
			Message: "Keep both adapters.", AnswerRoute: &route,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if created, err := f.engine.reconcileOperatorFeedback(t.Context()); err != nil || created != 1 {
		t.Fatalf("reconcileOperatorFeedback = %d, %v", created, err)
	}
	feedbackID := operatorFeedbackInvocationID("answer-before-publication")
	stage := domain.Stage{ID: operatorFeedbackStageID(feedbackID), Name: productionStageName}
	base, atTip, err := handoffConflictTipAdmission(t.Context(), f.store, f.run.ID, stage, feedbackID)
	if err != nil || atTip || base != (domain.BaseRevision{}) {
		t.Fatalf("tip admission for an answer with no published candidate = %+v, %t, %v; want the derived base", base, atTip, err)
	}
}
