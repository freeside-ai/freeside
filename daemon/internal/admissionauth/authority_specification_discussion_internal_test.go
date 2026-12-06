package admissionauth

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestSpecificationDiscussionMarkerAuthenticatesAsASpecificationInvocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	intent := domain.SpecificationDiscussionInvocationIntent{
		Version:            domain.SpecificationDiscussionInvocationIntentVersion,
		SpecificationRunID: "specification-run", ImplementationRunID: "run", ProjectID: "project", Iteration: 1,
		InvocationID: domain.SpecificationDiscussionInvocationID("command"), DiscussInvocationID: "inv-command",
		ConversationID: "conversation", ThroughSequence: 1, PrefixDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		ItemID: "spec-approval", ItemVersion: 2, SpecArtifactID: "specification", PolicyArtifactID: "policy",
		InputArtifactIDs: []domain.ArtifactID{"specification", "spec-discussion-command"},
	}
	payload, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, string(intent.InvocationID), engine.KindSpecificationDiscussionRequested, payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	authority := Authority{Store: st}
	specification, err := authority.authenticateSpecificationInvocation(ctx, intent.InvocationID, domain.ExecutionAdmission{
		RunID: "specification-other", StageID: "specify-specification-other", OperatingMode: domain.ModeUnattended,
	})
	if !specification || !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("discussion marker for another run = specification %t, error %v; want a specification refused with ErrParentKeyMismatch",
			specification, err)
	}
}
