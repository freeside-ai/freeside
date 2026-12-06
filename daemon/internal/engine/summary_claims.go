package engine

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func summaryClaimForInvocation(
	claims []domain.AgentClaim, invocationID domain.InvocationID,
) (domain.AgentClaim, bool) {
	matched := -1
	for i := range claims {
		if claims[i].Label != export.SummaryEvidenceLabel {
			continue
		}
		if matched >= 0 {
			return domain.AgentClaim{}, false
		}
		matched = i
	}
	if matched < 0 {
		return domain.AgentClaim{}, false
	}
	claim := claims[matched]
	if claim.Validate() != nil || claim.Text == nil ||
		claim.Text.MediaType != domain.MediaTypeTextMarkdown ||
		claim.Provenance.ProducerInvocationID != invocationID {
		return domain.AgentClaim{}, false
	}
	return claim, true
}

func normalizeSummaryClaims(
	claims []domain.AgentClaim, invocationID domain.InvocationID,
) []domain.AgentClaim {
	if len(claims) == 0 {
		return claims
	}
	if _, ok := summaryClaimForInvocation(claims, invocationID); ok {
		return claims
	}
	normalized := append([]domain.AgentClaim(nil), claims...)
	for i := range normalized {
		if normalized[i].Label == export.SummaryEvidenceLabel {
			normalized[i].Text = nil
		}
	}
	return normalized
}
