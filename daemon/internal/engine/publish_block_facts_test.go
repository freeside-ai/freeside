package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestHandoffBlockTextsNameTheBaseAdvanceRule(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		productionBlockBaseAdvanced,
		productionBlockHandoffConflict,
		productionBlockHandoffVerification,
		productionBlockReentryConflict,
		productionBlockReentryVerification,
		productionBlockReentryRoundLimit,
	} {
		facts, err := definitivePublishBlockFacts(reason)
		if err != nil {
			t.Fatalf("%q: %v", reason, err)
		}
		if facts.TrustRule == nil || *facts.TrustRule != domain.TrustRuleTargetBaseAdvanced || facts.HoldReason != nil {
			t.Errorf("%q facts = %+v, want the target_base_advanced rule", reason, facts)
		}
	}
}
