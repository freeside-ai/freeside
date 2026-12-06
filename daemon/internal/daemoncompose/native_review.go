package daemoncompose

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

const defaultNativeReviewerLogin = "chatgpt-codex-connector"

const nativeReviewCleanPassContent = "+1"

func buildNativeReviewObservations(
	obs publish.PullReviewObservation, binding domain.ReadyItemPRBinding,
	reviewers map[string]bool, observedAt time.Time,
) []domain.NativeReviewObservation {
	commentsByReview := map[int64][]publish.PullReviewComment{}
	for _, c := range obs.Comments {
		if !reviewers[canonicalReviewerLogin(c.AuthorLogin)] || c.ID <= 0 {
			continue
		}
		commentsByReview[c.ReviewID] = append(commentsByReview[c.ReviewID], c)
	}

	var observations []domain.NativeReviewObservation
	for _, rv := range obs.Reviews {
		login := canonicalReviewerLogin(rv.AuthorLogin)
		if !reviewers[login] || rv.ID <= 0 || rv.CommitID == "" {
			continue
		}
		comments := commentsByReview[rv.ID]
		sort.Slice(comments, func(i, j int) bool { return comments[i].ID < comments[j].ID })
		findings := make([]domain.Finding, 0, len(comments))
		for _, c := range comments {
			findings = append(findings, nativeFinding(c, binding.RunID))
		}
		observation := domain.NativeReviewObservation{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, PRNumber: binding.PRNumber,
			Provider: domain.NativeReviewCodexGitHub, Kind: domain.NativeReviewFindings,
			NativeID: rv.ID, AuthorLogin: login,
			ReviewCommitSHA: boundedNativeText(rv.CommitID), ReviewState: boundedNativeText(rv.State),
			BindingHeadSHA: binding.HeadSHA,
			SubmittedAt:    rv.SubmittedAt.UTC(), ObservedAt: observedAt,
			Findings: findings,
		}
		if observation.Validate() == nil {
			observations = append(observations, observation)
		}
	}

	for _, rn := range obs.Reactions {
		if !reviewers[canonicalReviewerLogin(rn.AuthorLogin)] || rn.ID <= 0 ||
			rn.Content != nativeReviewCleanPassContent || rn.CreatedAt.Before(binding.RecordedAt) {
			continue
		}
		observation := domain.NativeReviewObservation{
			Repo: binding.Repo, RepositoryID: binding.RepositoryID, PRNumber: binding.PRNumber,
			Provider: domain.NativeReviewCodexGitHub, Kind: domain.NativeReviewCleanPass,
			NativeID: rn.ID, AuthorLogin: canonicalReviewerLogin(rn.AuthorLogin), BindingHeadSHA: binding.HeadSHA,
			SubmittedAt: rn.CreatedAt.UTC(), ObservedAt: observedAt,
		}
		if observation.Validate() == nil {
			observations = append(observations, observation)
		}
	}
	return observations
}

func canonicalReviewerLogin(login string) string {
	return strings.TrimSuffix(login, "[bot]")
}

func nativeFinding(c publish.PullReviewComment, runID domain.RunID) domain.Finding {
	body := boundedNativeText(c.Body)
	path := boundedNativeText(c.Path)
	location := reviewCommentLocation(path, c.StartLine, c.Line)
	return domain.Finding{
		ID:        domain.FindingID(fmt.Sprintf("native-comment-%d", c.ID)),
		RunID:     runID,
		Source:    string(domain.NativeReviewCodexGitHub),
		Severity:  domain.FindingSeverity(nativeReviewBadge(body)),
		Location:  location,
		Message:   body,
		RawText:   body,
		CreatedAt: c.CreatedAt.UTC(),
	}
}

func reviewCommentLocation(path string, startLine, line int) *domain.FindingLocation {
	if path == "" {
		return nil
	}
	loc := domain.FindingLocation{Path: path}
	if line > 0 {
		start := line
		if startLine > 0 {
			start = startLine
		}
		loc.StartLine, loc.EndLine = start, line
	}
	return &loc
}

const nativeReviewBadgePrefixBytes = 512

func nativeReviewBadge(body string) string {
	if sev := shieldBadgeSeverity(body); sev != "" {
		return sev
	}
	return leadingBadgeSeverity(body)
}

func shieldBadgeSeverity(body string) string {
	prefix := body
	if len(prefix) > nativeReviewBadgePrefixBytes {
		prefix = prefix[:nativeReviewBadgePrefixBytes]
	}
	for {
		i := strings.Index(prefix, "![")
		if i < 0 {
			return ""
		}
		if sev := badgeToken(strings.TrimLeft(prefix[i+2:], " \t")); sev != "" {
			return sev
		}
		prefix = prefix[i+2:]
	}
}

func leadingBadgeSeverity(body string) string {
	return badgeToken(strings.TrimLeft(body, " \t\n\r*[("))
}

func badgeToken(s string) string {
	if len(s) < 2 || s[0] != 'P' {
		return ""
	}
	switch s[1] {
	case '0', '1', '2', '3':
	default:
		return ""
	}
	if len(s) > 2 {
		switch s[2] {
		case ' ', '\t', ':', ']', ')', '.', '-', ',', '*':
		default:
			return ""
		}
	}
	return s[:2]
}

func boundedNativeText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= domain.MaxNativeReviewTextBytes {
		return s
	}
	truncated := s[:domain.MaxNativeReviewTextBytes]
	return strings.ToValidUTF8(truncated, "")
}
