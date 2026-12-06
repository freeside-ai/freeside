package ward

import (
	"errors"
	"testing"
)

func TestHandoffJournalsTheWriterFailureBeforeDeletingTheObserverThatReadIt(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	fx.journalled()
	hs := testHandoffSpec()
	hs.Agent.OutcomeMarkerPath = fx.cfg.WorkspaceTarget + "/.freeside/evidence/writer-outcome"
	hs.Agent.Command = []string{
		"sh", "-c", "printf '%s 7\\n' " + WriterNoncePlaceholder + " > " + hs.Agent.OutcomeMarkerPath,
	}
	fx.rt.writerStatus = 7
	names := namesFor(hs.RunID)
	if _, err := fx.runSpec(t, hs); !errors.Is(err, ErrWriterFailed) {
		t.Fatalf("Handoff error = %v, want ErrWriterFailed", err)
	}
	failed := fx.rt.callIndex("journal-writer-failed " + hs.RunID)
	deleted := fx.rt.callIndex("delete-container " + names.WriterObserver)
	if failed == -1 || deleted == -1 || failed > deleted {
		t.Fatalf("writer failure journalled at %d, observer deleted at %d; want the journal first", failed, deleted)
	}
}
