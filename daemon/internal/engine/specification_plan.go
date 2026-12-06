package engine

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const implementationPlanMarker = "<!-- freeside-implementation-plan:v1 -->"

var planCommentAuthorAssociations = map[string]bool{
	"OWNER": true, "MEMBER": true, "COLLABORATOR": true,
}

func issueCommentsFirstPage(finalURL string) (int64, int, bool) {
	parsed, err := url.Parse(finalURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host != "api.github.com" ||
		parsed.RawPath != "" || parsed.Fragment != "" || parsed.User != nil ||
		parsed.RawQuery != "per_page=100" {
		return 0, 0, false
	}
	segments := strings.Split(parsed.Path, "/")
	if len(segments) != 6 || segments[0] != "" || segments[1] != "repositories" ||
		segments[3] != "issues" || segments[5] != "comments" {
		return 0, 0, false
	}
	repositoryID, err := strconv.ParseInt(segments[2], 10, 64)
	if err != nil || repositoryID <= 0 || strconv.FormatInt(repositoryID, 10) != segments[2] {
		return 0, 0, false
	}
	issue, err := strconv.Atoi(segments[4])
	if err != nil || issue <= 0 || strconv.Itoa(issue) != segments[4] {
		return 0, 0, false
	}
	return repositoryID, issue, true
}

func currentPlanCommentID(source specify.ResearchSource, body string, issue domain.IssueSubjectRef) (int64, bool) {
	if source.Status != 200 || source.Failure != "" {
		return 0, false
	}
	repositoryID, number, ok := issueCommentsFirstPage(source.FinalURL)
	if !ok || repositoryID != issue.RepositoryID || number != issue.IssueNumber {
		return 0, false
	}
	var comments []struct {
		ID                int64  `json:"id"`
		AuthorAssociation string `json:"author_association"`
		Body              string `json:"body"`
	}
	if err := json.Unmarshal([]byte(body), &comments); err != nil {
		return 0, false
	}
	var found int64
	matches := 0
	for _, comment := range comments {
		firstLine, _, _ := strings.Cut(comment.Body, "\n")
		if comment.ID <= 0 || !planCommentAuthorAssociations[comment.AuthorAssociation] ||
			strings.TrimSuffix(firstLine, "\r") != implementationPlanMarker {
			continue
		}
		found = comment.ID
		matches++
	}
	if matches != 1 {
		return 0, false
	}
	return found, true
}

func (e *Engine) specificationPlanCommentID(
	ctx context.Context, artifact domain.Artifact, evidence specify.ResearchEvidence,
) (int64, error) {
	if _, _, ok := issueCommentsFirstPage(evidence.Source.FinalURL); !ok {
		return 0, nil
	}
	runID, ok := domain.SpecificationRunIDFromInvocationID(artifact.Provenance.ProducerInvocationID)
	if !ok {
		return 0, nil
	}
	var issue *domain.IssueSubjectRef
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, runID)
		if err != nil || run.TaskID == "" {
			return err
		}
		task, err := tx.GetTask(ctx, run.TaskID)
		if err != nil {
			return err
		}
		issue = task.Issue()
		return nil
	}); err != nil {
		return 0, err
	}
	if issue == nil {
		return 0, nil
	}
	if id, ok := currentPlanCommentID(evidence.Source, evidence.Body, *issue); ok {
		return id, nil
	}
	return 0, nil
}
