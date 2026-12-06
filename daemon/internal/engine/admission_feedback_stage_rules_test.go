package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAFeedbackPrefixOutsideTheFeedbackStageIsNotAFeedbackWriter(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	discussionID := domain.OperatorFeedbackInvocationID("discussion-1")
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(t.Context(), string(discussionID),
			KindSpecificationDiscussionRequested, []byte(`{"invocation_id":"`+string(discussionID)+`"}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []domain.Stage{
		{ID: operatorFeedbackStageID(discussionID), Name: specificationStageName},
		{ID: "stage-discussion", Name: productionStageName},
	} {
		base, atTip, err := handoffConflictTipAdmission(t.Context(), f.store, f.run.ID, stage, discussionID)
		if err != nil || atTip || base != (domain.BaseRevision{}) {
			t.Fatalf("tip admission under stage %+v = %+v, %t, %v; want the derived base", stage, base, atTip, err)
		}
	}
}
