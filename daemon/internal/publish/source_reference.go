package publish

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	sourceReferenceMarkerName       = publicationtext.SourceReferenceMarkerName
	sourceReferenceOpenMarker       = "<!-- " + sourceReferenceMarkerName + " -->"
	sourceReferenceCloseMarker      = "<!-- /" + sourceReferenceMarkerName + " -->"
	maxRenderedSourceReferenceBytes = publicationtext.MaxRenderedSourceReferenceBytes
)

const policySourceIssueClosureGate = "gates.source_issue_closure"

func parseSourceIssueClosureHumanGate(policy domain.ResolvedPolicy) bool {
	for _, k := range policy.Keys {
		if k.Key == policySourceIssueClosureGate {
			value, err := strconv.ParseBool(k.Value)
			if err != nil {
				return true
			}
			return value
		}
	}
	return false
}

func containsSourceReferenceMarker(body string) bool {
	return publicationtext.ContainsSourceReferenceMarker(body)
}

type closureResolution struct {
	outcome   domain.ClosureOutcome
	target    int
	sourceURL string
	managed   bool
}

func (p *Publisher) resolveClosure(ctx context.Context, c Candidate, identity Identity) (closureResolution, error) {
	if c.ClosureInstanceID == "" {
		outcome, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{
			Approval: domain.ClosureApprovalStateNone,
		})
		if err != nil {
			return closureResolution{}, fmt.Errorf("resolve closure: %w", err)
		}
		return closureResolution{outcome: outcome, sourceURL: c.SourceIssueURL}, nil
	}
	var res closureResolution
	err := p.storeDecision.store.Read(ctx, func(tx *store.ReadTx) error {
		policy, err := tx.GetResolvedPolicy(ctx, c.RunID)
		if err != nil {
			return fmt.Errorf("resolve closure policy: %w", err)
		}
		humanGate := parseSourceIssueClosureHumanGate(policy)
		instance, err := tx.GetProposalInstance(ctx, c.ClosureInstanceID)
		if err != nil {
			return fmt.Errorf("resolve closure instance: %w", err)
		}
		closure := instance.Proposal.ClosureProposal
		if instance.Proposal.Kind != domain.EffectSourceIssueClosure || closure == nil {
			return fmt.Errorf("resolve closure: instance %q is not a source-issue closure: %w",
				c.ClosureInstanceID, ErrUnauthorizedPublication)
		}
		if closure.SubjectHandle != domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(c.RunID)) {
			return fmt.Errorf("resolve closure: instance %q is bound to another work unit: %w",
				c.ClosureInstanceID, ErrUnauthorizedPublication)
		}
		approval, err := tx.ClosureApprovalForInstance(ctx, c.ClosureInstanceID)
		if err != nil {
			return fmt.Errorf("resolve closure approval: %w", err)
		}
		_, openMerge, openFound, err := tx.OpenEffectItemForInstance(ctx, c.ClosureInstanceID)
		if err != nil {
			return fmt.Errorf("resolve closure open item: %w", err)
		}
		merge := domain.ProspectiveMerge{
			PublicationIdentity: identity.Digest(),
			CandidateHeadSHA:    c.HeadSHA,
			BaseRef:             c.BaseRef,
			BaseSHA:             c.BaseSHA,
		}
		state := reduceClosureApproval(approval, instance.Proposal, merge, openFound, openMerge)
		outcome, err := domain.ClosureOutcomeFor(domain.ClosureOutcomeInput{
			Proposal: closure, HumanGate: humanGate, Approval: state,
		})
		if err != nil {
			return fmt.Errorf("resolve closure outcome: %w", err)
		}
		res = closureResolution{
			outcome:   outcome,
			target:    closure.Target.IssueNumber,
			sourceURL: c.SourceIssueURL,
			managed:   humanGate,
		}
		return nil
	})
	if err != nil {
		return closureResolution{}, err
	}
	return res, nil
}

func reduceClosureApproval(
	approval *domain.ClosureApproval,
	proposal domain.EffectProposal,
	merge domain.ProspectiveMerge,
	openFound bool,
	openMerge *domain.ProspectiveMerge,
) domain.ClosureApprovalState {
	if approval != nil && approval.AuthorizesClose(proposal, merge) {
		switch approval.Actor {
		case domain.ClosureApprovalActorPolicy:
			return domain.ClosureApprovalStatePolicy
		case domain.ClosureApprovalActorHuman:
			return domain.ClosureApprovalStateHuman
		}
	}
	if openFound && openMerge != nil && *openMerge == merge {
		return domain.ClosureApprovalStateNone
	}
	return domain.ClosureApprovalStateDeclined
}

func renderSourceReference(res closureResolution) (string, error) {
	if res.outcome.Reference == "" {
		return "", nil
	}
	var line string
	switch res.outcome.Reference {
	case domain.ClosureReferenceCloses:
		line = fmt.Sprintf("Closes #%d", res.target)
	case domain.ClosureReferenceRefs:
		line = fmt.Sprintf("Refs #%d", res.target)
	case domain.ClosureReferenceDescriptiveLink:
		if res.sourceURL == "" {
			return "", nil
		}
		line = "Source issue: " + res.sourceURL
	default:
		return "", fmt.Errorf("invalid closure reference %q", res.outcome.Reference)
	}
	section := fmt.Sprintf("%s\n\n%s\n\n%s",
		sourceReferenceOpenMarker, line, sourceReferenceCloseMarker)
	if len(section) > maxRenderedSourceReferenceBytes {
		return "", fmt.Errorf("source reference section exceeds %d bytes", maxRenderedSourceReferenceBytes)
	}
	return section, nil
}

const whyHeading = "## Why"

func placeSourceReference(reference, prose string) string {
	if reference == "" {
		return prose
	}
	if prose == "" {
		return reference
	}
	end, ok := whySectionEnd(prose)
	if !ok {
		return reference + "\n\n" + prose
	}
	before := strings.TrimRight(prose[:end], "\n")
	after := prose[end:]
	if after == "" {
		return before + "\n\n" + reference
	}
	return before + "\n\n" + reference + "\n\n" + after
}

func whySectionEnd(prose string) (int, bool) {
	first, rest, _ := strings.Cut(prose, "\n")
	if first != whyHeading {
		return 0, false
	}
	offset := len(first) + 1
	if strings.Contains(prose, "\r") {
		return 0, false
	}
	var fence string
	for rest != "" {
		line, next, _ := strings.Cut(rest, "\n")
		switch {
		case fence != "":
			if publicationtext.ClosesFence(line, fence) {
				fence = ""
			}
		case publicationtext.FenceOpener(line) != "":
			if line[0] != '`' && line[0] != '~' {
				return 0, false
			}
			fence = publicationtext.FenceOpener(line)
		case strings.HasPrefix(line, "## "):
			return offset, true
		case strings.HasPrefix(strings.TrimLeft(line, " \t"), "<"):
			return 0, false
		}
		offset += len(line) + 1
		rest = next
	}
	if fence != "" {
		return 0, false
	}
	return len(prose), true
}
