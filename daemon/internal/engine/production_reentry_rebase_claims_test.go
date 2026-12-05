package engine

import (
	"errors"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestProveReentryRebaseReviewsTheHeadWhenTheTransportHasNoProofSeam(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{transport: fetchBaseTransport{}}
	task := productionPublicationTask{RunID: "run-1", Successor: &domain.PublicationSuccessor{
		Reentry: &domain.PublicationSuccessorReentry{Reason: domain.ReadinessInvalidationHeadChanged},
	}}
	done, err := w.proveReentryRebase(t.Context(), task, stubPublicationCheckout{}, domain.ReadyItemPRBinding{})
	if done || err != nil {
		t.Fatalf("proveReentryRebase() = %t, %v; want the head reviewed as before", done, err)
	}
}

func TestUnprovableLeavesOnlyTransportAndMissingHeadFailuresUnproven(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{
		publish.ErrGitTransport, publish.ErrReviewedHeadUnavailable,
		publish.ErrRemoteMissingHead, publish.ErrRemoteMissingBase,
	} {
		if !unprovable(fmt.Errorf("fetch: %w", sentinel)) {
			t.Errorf("unprovable(%v) = false, want the head left unproven", sentinel)
		}
	}
	if unprovable(errors.New("prove rebase: disk full")) {
		t.Error("an unrelated failure read as unprovable instead of failing the pass")
	}
}
