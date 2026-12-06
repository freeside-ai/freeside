package publish

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

type LabelIssue struct {
	Number   int
	State    string
	HasLabel bool
}

type labelIssueResponse struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	PullRequest *struct {
		URL string `json:"url"`
	} `json:"pull_request"`
}

func (f *forge) getLabelIssues(ctx context.Context, repo repoRef, label, etag string) (listRead[LabelIssue], error) {
	if label == "" {
		return listRead[LabelIssue]{}, errors.New("get label issues: empty label")
	}
	path := fmt.Sprintf("/repos/%s/issues?labels=%s&state=open&per_page=100",
		repo.path(), url.QueryEscape(label))
	raw, resultETag, notModified, multiPage, err := fetchConditionalList[labelIssueResponse](ctx, f, repo, path, etag)
	if err != nil {
		return listRead[LabelIssue]{}, fmt.Errorf("get label issues: %w", err)
	}
	if notModified {
		return listRead[LabelIssue]{NotModified: true, ETag: etag}, nil
	}
	issues := make([]LabelIssue, 0, len(raw))
	for _, item := range raw {
		if item.PullRequest != nil {
			continue
		}
		if item.Number <= 0 {
			return listRead[LabelIssue]{}, errors.New("get label issues: entry carries no issue number")
		}
		if item.State == "" {
			return listRead[LabelIssue]{}, errors.New("get label issues: entry carries no state")
		}
		hasLabel := false
		for _, l := range item.Labels {
			if strings.EqualFold(l.Name, label) {
				hasLabel = true
				break
			}
		}
		issues = append(issues, LabelIssue{Number: item.Number, State: item.State, HasLabel: hasLabel})
	}
	if multiPage {
		resultETag = ""
	}
	return listRead[LabelIssue]{Items: issues, ETag: resultETag}, nil
}
