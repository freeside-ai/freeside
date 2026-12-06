package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRequalifyingAChoiceNeedsTheSameOfferPoolAndRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	offered := domain.AlternateAgentOffer{
		Enrollment: second.ID, Pool: routerSecondPool, Harness: domain.HarnessClientClaudeCode,
		Model: "claude-implementer-test", Qualification: domain.AlternateAgentDifferentPool,
	}
	requalify := func(chosen domain.AlternateAgentOffer) error {
		return f.store.Read(ctx, func(tx *store.ReadTx) error {
			return f.selection.requalifyAlternate(ctx, tx, failure, chosen, agentTestAt.Add(time.Minute))
		})
	}
	if err := requalify(offered); err != nil {
		t.Fatalf("the offered choice did not requalify: %v", err)
	}
	otherPool, otherRule, unoffered := offered, offered, offered
	otherPool.Pool = routerMainPool
	otherRule.Qualification = domain.AlternateAgentValidGeneration
	unoffered.Enrollment = agentTestEnrollment
	for name, chosen := range map[string]domain.AlternateAgentOffer{
		"another pool": otherPool, "another rule": otherRule, "an enrollment not offered": unoffered,
	} {
		if err := requalify(chosen); !errors.Is(err, signet.ErrAlternateAgentNotQualified) {
			t.Errorf("%s: requalify = %v, want ErrAlternateAgentNotQualified", name, err)
		}
	}
}
