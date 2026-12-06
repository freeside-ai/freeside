package publish

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	verificationMarkerName              = publicationtext.VerificationMarkerName
	verificationOpenMarker              = "<!-- " + verificationMarkerName + " -->"
	verificationCloseMarker             = "<!-- /" + verificationMarkerName + " -->"
	verificationHeading                 = "## Verification"
	maxRenderedVerificationSteps        = 24
	maxRenderedVerificationArgvBytes    = 512
	verificationHeadPrefixLen           = 8
	maxRenderedVerificationClaimBytes   = publicationtext.MaxRenderedAdvisoryClaimBytes
	maxRenderedVerificationFindings     = 20
	maxOmittedFindingsLineBytes         = 96
	maxRenderedVerificationSectionBytes = publicationtext.MaxRenderedVerificationBytes +
		publicationtext.MinRenderedDispositionHistoryBytes
	verificationNoCILine = "- Not run: an independent check; " +
		"Freeside found no CI for this repository\n"
	verificationClosingLine = "Freeside ran only the checks listed here. " +
		"The rest of this description is its author's account."
)

func candidateVerificationReport(c Candidate) (verify.Report, *domain.Artifact, error) {
	var artifact *domain.Artifact
	for i := range c.Artifacts {
		if c.Artifacts[i].Type == domain.ArtifactKindVerificationReport {
			if artifact != nil {
				return verify.Report{}, nil, fmt.Errorf("multiple verification reports: %w", ErrUnauthorizedPublication)
			}
			artifact = &c.Artifacts[i]
		}
	}
	if artifact == nil && len(c.VerificationReport) == 0 {
		return verify.Report{}, nil, nil
	}
	if artifact == nil || len(c.VerificationReport) == 0 || c.ImportResult == nil ||
		artifact.Digest != domain.Digest(contentaddr.Sum(c.VerificationReport)) {
		return verify.Report{}, nil, fmt.Errorf("verification report or import result missing or unbound: %w", ErrUnauthorizedPublication)
	}
	rep, err := verify.ParseReport(c.VerificationReport)
	if err != nil {
		return verify.Report{}, nil, fmt.Errorf("verification report: %w: %w", err, ErrUnauthorizedPublication)
	}
	if c.RecipeDigest == nil || rep.HeadSHA != c.HeadSHA || rep.RecipeDigest != *c.RecipeDigest {
		return verify.Report{}, nil, fmt.Errorf("verification report does not describe candidate: %w", ErrUnauthorizedPublication)
	}
	if rep.EvaluatedSHA != "" {
		return verify.Report{}, nil, fmt.Errorf(
			"verification report evaluated a prospective merge, not the candidate head: %w", ErrUnauthorizedPublication,
		)
	}
	return rep, artifact, nil
}

func validateVerificationCandidate(c Candidate, auth domain.CandidateAuthorization) (verify.Report, domain.Digest, error) {
	rep, artifact, err := candidateVerificationReport(c)
	if err != nil || artifact == nil {
		return rep, "", err
	}
	imported, err := json.Marshal(c.ImportResult)
	if err != nil {
		return verify.Report{}, "", fmt.Errorf("digest import result: %w: %w", err, ErrUnauthorizedPublication)
	}
	if rep.BaseSHA != auth.BaseSHA || domain.VerificationOutcome(rep.Outcome) != auth.VerificationOutcome ||
		domain.Digest(contentaddr.Sum(imported)) != auth.ImportResultDigest {
		return verify.Report{}, "", fmt.Errorf("verification or import result disagrees with authorization: %w", ErrUnauthorizedPublication)
	}
	return rep, artifact.Digest, nil
}

func renderVerification(rep *verify.Report, history *DispositionHistory, noCI bool) (string, error) {
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n\n%s\n\n", verificationOpenMarker, verificationHeading)
	if rep != nil {
		at := rep.HeadSHA[:min(len(rep.HeadSHA), verificationHeadPrefixLen)]
		for i, step := range rep.Steps {
			if i == maxRenderedVerificationSteps {
				fmt.Fprintf(&out, "- Omitted %d further recipe commands.\n", len(rep.Steps)-i)
				break
			}
			command := inertClaim(commandLine(step.Argv), maxRenderedVerificationArgvBytes)
			if step.NotApplicable != nil {
				fmt.Fprintf(&out, "- Not run: %s, no changed path can affect it\n", command)
			} else if step.ExitCode == 0 {
				fmt.Fprintf(&out, "- Passed: %s, run by Freeside at %s\n", command, dispositionCode(at))
			} else {
				fmt.Fprintf(&out, "- Attempted: %s, run by Freeside at %s, exit %d\n", command, dispositionCode(at), step.ExitCode)
			}
		}
	}
	if noCI {
		out.WriteString(verificationNoCILine)
	}
	tail := "\n" + verificationClosingLine + "\n\n" + verificationCloseMarker
	if history != nil {
		if err := history.validate(); err != nil {
			return "", fmt.Errorf("render verification review: %w", err)
		}
		out.WriteString(reviewBullet(*history))
		findings := unresolvedFindingLines(*history)
		for i, line := range findings {
			if i == maxRenderedVerificationFindings ||
				out.Len()+len(line)+maxOmittedFindingsLineBytes+len(tail) > maxRenderedVerificationSectionBytes {
				fmt.Fprintf(&out, "  - %d more declined or deferred findings are recorded in Freeside.\n", len(findings)-i)
				break
			}
			out.WriteString(line)
		}
	}
	out.WriteString(tail)
	if out.Len() > maxRenderedVerificationSectionBytes {
		return "", fmt.Errorf("verification section exceeds %d bytes", maxRenderedVerificationSectionBytes)
	}
	return out.String(), nil
}

func reviewBullet(h DispositionHistory) string {
	if len(h.dispositions) == 0 {
		return "- Passed: independent review, no findings\n"
	}
	counts := map[domain.ReviewDisposition]int{}
	for _, disposition := range h.dispositions {
		counts[disposition.Disposition]++
	}
	return fmt.Sprintf("- Passed: independent review, %s, %s (%d fixed, %d declined, %d deferred)\n",
		plural(len(h.reviews), "round"), plural(len(h.dispositions), "finding"),
		counts[domain.ReviewDispositionFixed], counts[domain.ReviewDispositionDeclined],
		counts[domain.ReviewDispositionDeferred])
}

func unresolvedFindingLines(h DispositionHistory) []string {
	findings := make(map[domain.FindingID]domain.Finding, len(h.findings))
	for _, finding := range h.findings {
		findings[finding.ID] = finding
	}
	var lines []string
	for _, disposition := range h.dispositions {
		var label string
		switch disposition.Disposition {
		case domain.ReviewDispositionDeclined:
			label = "Declined"
		case domain.ReviewDispositionDeferred:
			label = "Deferred"
		case domain.ReviewDispositionFixed:
			continue
		}
		if label == "" {
			continue
		}
		finding := findings[disposition.FindingID]
		var line strings.Builder
		line.WriteString("  - " + label)
		if finding.Location != nil {
			line.WriteString(" at " + inertClaim(finding.Location.String(), maxRenderedVerificationClaimBytes))
		}
		fmt.Fprintf(&line, ": reviewer said (claim) %s; recorded reason (claim) %s\n",
			inertClaim(finding.Message, maxRenderedVerificationClaimBytes),
			inertClaim(disposition.Reason, maxRenderedVerificationClaimBytes))
		lines = append(lines, line.String())
	}
	return lines
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func commandLine(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

func shellQuote(arg string) string {
	if arg != "" && strings.Trim(arg, shellSafeChars) == "" {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

const shellSafeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-./:=@%+,"
