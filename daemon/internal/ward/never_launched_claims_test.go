package ward

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestNeverLaunchedRefusesAJournalReadErrorOtherThanNotFound(t *testing.T) {
	t.Parallel()
	runID := testHandoffSpec().RunID
	fx := newHandoffFixture(t)
	j := fx.journalled()
	j.failGet = map[string]error{runID: errors.New("fixture journal unreadable")}
	err := fx.backend(t).NeverLaunched(t.Context(), runID, domain.InvocationID("inv-remediate-2-run-1"))
	if err == nil || !strings.Contains(err.Error(), "inspect handoff journal") {
		t.Fatalf("NeverLaunched = %v, want a refusal naming the journal read", err)
	}
}
