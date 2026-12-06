package domain

import (
	"slices"
	"testing"
)

func TestExecutionOutcomeStatusesExcludeCompletedWorkSinceTheExportAuthenticatesIt(t *testing.T) {
	t.Parallel()
	for _, completed := range []ExecutionOutcomeStatus{"completed", "succeeded", "exported"} {
		if completed.valid() {
			t.Errorf("outcome status %q is valid; completed work belongs to ExecutionExport", completed)
		}
		if slices.Contains(AllExecutionOutcomeStatuses, completed) {
			t.Errorf("AllExecutionOutcomeStatuses registers %q; completed work belongs to ExecutionExport", completed)
		}
	}
}
