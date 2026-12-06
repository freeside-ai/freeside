package engine

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestOptionalDigestIsTreatsAnEmptyWantAsAbsent(t *testing.T) {
	t.Parallel()
	bound := domain.Digest("sha256:" + strings.Repeat("1", 64))
	if !optionalDigestIs(nil, "") {
		t.Error("an absent binding did not match an empty want")
	}
	if optionalDigestIs(nil, bound) {
		t.Error("an absent binding matched a digest")
	}
	if !optionalDigestIs(&bound, bound) {
		t.Error("a binding did not match its own digest")
	}
	other := domain.Digest("sha256:" + strings.Repeat("2", 64))
	if optionalDigestIs(&bound, other) {
		t.Error("a binding matched another digest")
	}
}

func TestReattemptSpecRefusesMalformedRequestsBeforeReading(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	digest := domain.Digest("sha256:" + strings.Repeat("1", 64))
	for name, spec := range map[string]ProductionReattemptSpec{
		"both a parent run and a campaign":        {ParentRunID: "run-1", CampaignID: "campaign-1", Reason: "retry"},
		"a command without its failed invocation": {ParentRunID: "run-1", Reason: "retry", OperatorCommandID: "command-1"},
		"a choice without its command":            {ParentRunID: "run-1", Reason: "retry", AlternateAgentRetryID: digest},
	} {
		_, err := ReattemptProductionRun(t.Context(), st, spec)
		if err == nil || errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s = %v, want a refusal before any read", name, err)
		}
	}
}
