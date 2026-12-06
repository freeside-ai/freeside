package publish

import (
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
)

const (
	advisoriesMarkerName          = publicationtext.AdvisoriesMarkerName
	advisoriesOpenMarker          = "<!-- " + advisoriesMarkerName + " -->"
	advisoriesCloseMarker         = "<!-- /" + advisoriesMarkerName + " -->"
	advisoriesHeading             = publicationtext.AdvisoriesHeading
	maxRenderedAdvisories         = publicationtext.MaxRenderedAdvisories
	maxRenderedAdvisoryClaimBytes = publicationtext.MaxRenderedAdvisoryClaimBytes
	maxRenderedAdvisoriesBytes    = publicationtext.MaxRenderedAdvisoriesBytes
)

func AdvisoryFindings(findings []domain.CandidateFinding) []domain.CandidateFinding {
	var advisories []domain.CandidateFinding
	for _, finding := range findings {
		if finding.Disposition == domain.DispositionAdvisory {
			advisories = append(advisories, finding)
		}
	}
	return advisories
}

func renderAdvisories(findings []domain.CandidateFinding) string {
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n\n%s\n\n", advisoriesOpenMarker, advisoriesHeading)
	out.WriteString("This change edits paths Freeside classes as control-plane content and " +
		"publishes them as reviewed repository content instead of blocking (plan §5.8). " +
		"Freeside composes agent and reviewer instructions from the trusted base, never " +
		"from a candidate, so these edits could not govern their own review; once merged " +
		"they govern later runs. Review them deliberately.\n\n")
	if slices.ContainsFunc(findings, isWorkflowAdvisory) {
		out.WriteString("Workflow edits act before review: GitHub runs this candidate's workflows " +
			"when the pull request opens, with a same-repository pull-request job's " +
			"grants. Check what ran before merging.\n\n")
	}
	for i, finding := range findings {
		if i == maxRenderedAdvisories {
			fmt.Fprintf(&out, "- %d more advisory findings omitted; the complete set is bound in the candidate authorization.\n",
				len(findings)-maxRenderedAdvisories)
			break
		}
		label := "control plane"
		if finding.Category != nil {
			label = dispositionLabel(string(*finding.Category))
		}
		location := "path bytes " + boundedInertClaim(finding.PathHex, maxRenderedAdvisoryClaimBytes)
		if finding.Path != "" {
			location = boundedInertClaim(finding.Path, maxRenderedAdvisoryClaimBytes)
		}
		fmt.Fprintf(&out, "- %s: %s (%s", label, location, boundedInertClaim(finding.Kind, maxRenderedAdvisoryClaimBytes))
		if finding.Detail != "" {
			fmt.Fprintf(&out, "; %s", boundedInertClaim(finding.Detail, maxRenderedAdvisoryClaimBytes))
		}
		out.WriteString(")\n")
	}
	fmt.Fprintf(&out, "\n%s", advisoriesCloseMarker)
	return out.String()
}

func isWorkflowAdvisory(finding domain.CandidateFinding) bool {
	return finding.Category != nil && *finding.Category == domain.ControlPlaneWorkflowConfiguration
}
