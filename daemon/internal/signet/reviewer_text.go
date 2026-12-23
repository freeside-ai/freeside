package signet

import (
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
)

func withholdCredentialText(item domain.AttentionItem) domain.AttentionItem {
	item.Reason = reviewjournal.ServableText(item.Reason)
	if item.FindingAdjudication != nil {
		binding := *item.FindingAdjudication
		binding.Proposals = slices.Clone(binding.Proposals)
		for i := range binding.Proposals {
			proposal := &binding.Proposals[i]
			proposal.FindingMessage = reviewjournal.ServableText(proposal.FindingMessage)
			proposal.Rationale = reviewjournal.ServableText(proposal.Rationale)
			proposal.Evidence = servableTexts(proposal.Evidence)
			proposal.CitedRules = servableTexts(proposal.CitedRules)
			proposal.Assumptions = servableTexts(proposal.Assumptions)
			proposal.OpenQuestions = servableTexts(proposal.OpenQuestions)
			proposal.OfferedAlternatives = slices.Clone(proposal.OfferedAlternatives)
			for j := range proposal.OfferedAlternatives {
				alternative := &proposal.OfferedAlternatives[j]
				alternative.Consequence = reviewjournal.ServableText(alternative.Consequence)
			}
		}
		item.FindingAdjudication = &binding
	}
	if item.ReviewDispute != nil {
		binding := *item.ReviewDispute
		binding.Findings = slices.Clone(binding.Findings)
		for i := range binding.Findings {
			finding := &binding.Findings[i]
			finding.Message = reviewjournal.ServableText(finding.Message)
			if finding.Adjudication != nil {
				adjudication := *finding.Adjudication
				adjudication.Rationale = reviewjournal.ServableText(adjudication.Rationale)
				finding.Adjudication = &adjudication
			}
		}
		item.ReviewDispute = &binding
	}
	return item
}

func servableTexts(texts []string) []string {
	texts = slices.Clone(texts)
	for i := range texts {
		texts[i] = reviewjournal.ServableText(texts[i])
	}
	return texts
}
