package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestDurablePublicationConflictReasonNamesTheForeignPullRequestAndBothRemedies(t *testing.T) {
	t.Parallel()
	foreign := fmt.Errorf("publish: %w", &publish.ForeignPullRequestError{Number: 3, Branch: "freeside/run-1"})
	reason := durablePublicationConflictReason(foreign)
	for _, want := range []string{"pull request #3 on branch freeside/run-1", "restore the marker", "freesided abandon"} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason = %q, want it to say %q", reason, want)
		}
	}
	if got := durablePublicationConflictReason(errors.New("another conflict")); got != productionBlockConflict {
		t.Errorf("reason without a foreign pull request = %q, want the generic conflict reason", got)
	}
}
