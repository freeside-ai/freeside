package domain

import (
	"fmt"
	"strings"
)

type PrerequisiteHold struct {
	Issues []UnmergedPrerequisite `json:"issues"`
}

type UnmergedPrerequisite struct {
	IssueNumber    int  `json:"issue_number"`
	ClosedUnmerged bool `json:"closed_unmerged"`
}

func (h PrerequisiteHold) Validate() error {
	if len(h.Issues) == 0 {
		return fmt.Errorf("prerequisite hold names no issue: %w", ErrEmptyField)
	}
	for i, issue := range h.Issues {
		if issue.IssueNumber <= 0 {
			return fmt.Errorf("prerequisite hold issue %d: %w", issue.IssueNumber, ErrNonPositive)
		}
		if i > 0 && issue.IssueNumber <= h.Issues[i-1].IssueNumber {
			return fmt.Errorf("prerequisite hold issue %d repeated or out of order: %w",
				issue.IssueNumber, ErrDependenciesNotCanonical)
		}
	}
	return nil
}

type PrerequisitesUnmergedError struct {
	Hold PrerequisiteHold
}

func (e *PrerequisitesUnmergedError) Error() string {
	issues := make([]string, len(e.Hold.Issues))
	for i, issue := range e.Hold.Issues {
		issues[i] = fmt.Sprintf("#%d", issue.IssueNumber)
		if issue.ClosedUnmerged {
			issues[i] += " (closed without a merge)"
		}
	}
	return fmt.Sprintf("%s: %s", ErrPrerequisitesUnmerged, strings.Join(issues, ", "))
}

func (e *PrerequisitesUnmergedError) Is(target error) bool { return target == ErrPrerequisitesUnmerged }
