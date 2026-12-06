package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type CompletionCriterionKind string

const (
	CompletionBoundIssueClosedByMergedPR CompletionCriterionKind = "bound_issue_closed_by_merged_pr"
	CompletionBoundPRMerged              CompletionCriterionKind = "bound_pr_merged"
)

var AllCompletionCriterionKinds = []CompletionCriterionKind{
	CompletionBoundIssueClosedByMergedPR,
	CompletionBoundPRMerged,
}

func (k CompletionCriterionKind) valid() bool {
	switch k {
	case CompletionBoundIssueClosedByMergedPR, CompletionBoundPRMerged:
		return true
	default:
		return false
	}
}

func (k CompletionCriterionKind) requiresBoundIssue() bool {
	switch k {
	case CompletionBoundIssueClosedByMergedPR:
		return true
	case CompletionBoundPRMerged:
		return false
	}
	return false
}

type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestClosed PullRequestState = "closed"
)

var AllPullRequestStates = []PullRequestState{PullRequestOpen, PullRequestClosed}

func (s PullRequestState) valid() bool {
	switch s {
	case PullRequestOpen, PullRequestClosed:
		return true
	default:
		return false
	}
}

type IssueState string

const (
	IssueOpen   IssueState = "open"
	IssueClosed IssueState = "closed"
)

var AllIssueStates = []IssueState{IssueOpen, IssueClosed}

func (s IssueState) valid() bool {
	switch s {
	case IssueOpen, IssueClosed:
		return true
	default:
		return false
	}
}

func WorkUnitIDForRun(runID RunID) WorkUnitID {
	return WorkUnitID("workunit-" + string(runID))
}

func CanonicalDeclaredPaths(policy ResolvedPolicy) []string {
	for _, key := range policy.Keys {
		if key.Key != "paths" {
			continue
		}
		var paths []string
		for _, part := range strings.Split(key.Value, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				paths = append(paths, trimmed)
			}
		}
		slices.Sort(paths)
		return slices.Compact(paths)
	}
	return nil
}

type WorkUnitDeclarationInput struct {
	CompletionCriterion CompletionCriterionKind `json:"completion_criterion"`
	BoundIssue          *int                    `json:"bound_issue,omitempty"`
	DependsOnIssues     []int                   `json:"depends_on_issues,omitempty"`
	DeclaredPaths       []string                `json:"declared_paths,omitempty"`
	ContractSerialized  bool                    `json:"contract_serialized"`
}

type WorkUnitDeclaration struct {
	ID                  WorkUnitID              `json:"id"`
	RunID               RunID                   `json:"run_id"`
	ProjectID           ProjectID               `json:"project_id"`
	CompletionCriterion CompletionCriterionKind `json:"completion_criterion"`
	BoundIssue          *int                    `json:"bound_issue,omitempty"`
	DependsOnIssues     []int                   `json:"depends_on_issues,omitempty"`
	DeclaredPaths       []string                `json:"declared_paths,omitempty"`
	ContractSerialized  bool                    `json:"contract_serialized"`
	DeclaredAt          time.Time               `json:"declared_at"`
}

func (d WorkUnitDeclaration) Validate() error {
	if d.ID == "" {
		return fmt.Errorf("work unit id: %w", ErrEmptyID)
	}
	if d.RunID == "" {
		return fmt.Errorf("work unit %s run_id: %w", d.ID, ErrEmptyID)
	}
	if d.ID != WorkUnitIDForRun(d.RunID) {
		return fmt.Errorf("work unit id %q is not derived from run %q: %w",
			d.ID, d.RunID, ErrWorkUnitInconsistent)
	}
	if d.ProjectID == "" {
		return fmt.Errorf("work unit %s project_id: %w", d.ID, ErrEmptyID)
	}
	if !d.CompletionCriterion.valid() {
		return fmt.Errorf("work unit %s completion_criterion %q: %w",
			d.ID, d.CompletionCriterion, ErrInvalidCompletionCriterion)
	}
	if d.CompletionCriterion.requiresBoundIssue() && d.BoundIssue == nil {
		return fmt.Errorf("work unit %s criterion %s without bound_issue: %w",
			d.ID, d.CompletionCriterion, ErrWorkUnitInconsistent)
	}
	if d.BoundIssue != nil && *d.BoundIssue <= 0 {
		return fmt.Errorf("work unit %s bound_issue %d: %w", d.ID, *d.BoundIssue, ErrNonPositive)
	}
	for _, n := range d.DependsOnIssues {
		if n <= 0 {
			return fmt.Errorf("work unit %s depends_on_issues %d: %w", d.ID, n, ErrNonPositive)
		}
	}
	if !slices.IsSorted(d.DependsOnIssues) || hasAdjacentDuplicate(d.DependsOnIssues) {
		return fmt.Errorf("work unit %s depends_on_issues: %w", d.ID, ErrDependenciesNotCanonical)
	}
	for _, p := range d.DeclaredPaths {
		if p == "" {
			return fmt.Errorf("work unit %s declared_paths entry: %w", d.ID, ErrEmptyField)
		}
	}
	if !slices.IsSorted(d.DeclaredPaths) || hasAdjacentDuplicate(d.DeclaredPaths) {
		return fmt.Errorf("work unit %s declared_paths: %w", d.ID, ErrDeclaredPathsNotCanonical)
	}
	if d.DeclaredAt.IsZero() {
		return fmt.Errorf("work unit %s declared_at: %w", d.ID, ErrMissingTimestamp)
	}
	if d.DeclaredAt.Location() != time.UTC {
		return fmt.Errorf("work unit %s declared_at: %w", d.ID, ErrTimestampNotUTC)
	}
	return nil
}

func hasAdjacentDuplicate[T comparable](s []T) bool {
	for i := 1; i < len(s); i++ {
		if s[i] == s[i-1] {
			return true
		}
	}
	return false
}

func NewWorkUnitDeclaration(
	in WorkUnitDeclarationInput, runID RunID, projectID ProjectID, declaredAt time.Time,
) (WorkUnitDeclaration, error) {
	d := WorkUnitDeclaration{
		ID: WorkUnitIDForRun(runID), RunID: runID, ProjectID: projectID,
		CompletionCriterion: in.CompletionCriterion,
		BoundIssue:          in.BoundIssue,
		DependsOnIssues:     in.DependsOnIssues,
		DeclaredPaths:       in.DeclaredPaths,
		ContractSerialized:  in.ContractSerialized,
		DeclaredAt:          declaredAt.UTC(),
	}
	if len(d.DependsOnIssues) == 0 {
		d.DependsOnIssues = nil
	}
	if len(d.DeclaredPaths) == 0 {
		d.DeclaredPaths = nil
	}
	if err := d.Validate(); err != nil {
		return WorkUnitDeclaration{}, err
	}
	return d, nil
}

type WorkUnitPRBinding struct {
	UnitID       WorkUnitID `json:"unit_id"`
	Repo         string     `json:"repo"`
	RepositoryID int64      `json:"repository_id"`
	PRNumber     int        `json:"pr_number"`
	BaseRef      string     `json:"base_ref"`
	HeadSHA      string     `json:"head_sha"`
	RecordedAt   time.Time  `json:"recorded_at"`
}

type ReadyItemPRBinding struct {
	ItemID                  ItemID       `json:"item_id"`
	RunID                   RunID        `json:"run_id"`
	ProducingInvocationID   InvocationID `json:"producing_invocation_id"`
	PublicationInvocationID InvocationID `json:"publication_invocation_id"`
	PublicationIdentity     Digest       `json:"publication_identity"`
	Repo                    string       `json:"repo"`
	RepositoryID            int64        `json:"repository_id"`
	PRNumber                int          `json:"pr_number"`
	BaseRef                 string       `json:"base_ref"`
	HeadSHA                 string       `json:"head_sha"`
	RecordedAt              time.Time    `json:"recorded_at"`
}

func (b ReadyItemPRBinding) Validate() error {
	if b.ItemID == "" {
		return fmt.Errorf("ready item pr binding item_id: %w", ErrEmptyID)
	}
	if b.RunID == "" {
		return fmt.Errorf("ready item pr binding run_id: %w", ErrEmptyID)
	}
	if b.ProducingInvocationID == "" {
		return fmt.Errorf("ready item pr binding producing_invocation_id: %w", ErrEmptyID)
	}
	if b.PublicationInvocationID == "" {
		return fmt.Errorf("ready item pr binding publication_invocation_id: %w", ErrEmptyID)
	}
	if !contentaddr.Valid(string(b.PublicationIdentity)) {
		return fmt.Errorf("ready item pr binding publication_identity %q: %w",
			b.PublicationIdentity, ErrEmptyField)
	}
	for name, value := range map[string]string{
		"repo": b.Repo, "base_ref": b.BaseRef, "head_sha": b.HeadSHA,
	} {
		if value == "" {
			return fmt.Errorf("ready item pr binding %s %s: %w", b.ItemID, name, ErrEmptyField)
		}
	}
	if b.RepositoryID <= 0 {
		return fmt.Errorf("ready item pr binding %s repository_id %d: %w",
			b.ItemID, b.RepositoryID, ErrNonPositive)
	}
	if b.PRNumber <= 0 {
		return fmt.Errorf("ready item pr binding %s pr_number %d: %w",
			b.ItemID, b.PRNumber, ErrNonPositive)
	}
	if b.RecordedAt.IsZero() {
		return fmt.Errorf("ready item pr binding %s recorded_at: %w", b.ItemID, ErrMissingTimestamp)
	}
	if b.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("ready item pr binding %s recorded_at: %w", b.ItemID, ErrTimestampNotUTC)
	}
	return nil
}

type HeldItemPRBinding ReadyItemPRBinding

func (b HeldItemPRBinding) Validate() error {
	if err := ReadyItemPRBinding(b).Validate(); err != nil {
		return fmt.Errorf("held item pr binding: %w", err)
	}
	return nil
}

func (b WorkUnitPRBinding) Validate() error {
	if b.UnitID == "" {
		return fmt.Errorf("work unit pr binding unit_id: %w", ErrEmptyID)
	}
	for name, v := range map[string]string{
		"repo": b.Repo, "base_ref": b.BaseRef, "head_sha": b.HeadSHA,
	} {
		if v == "" {
			return fmt.Errorf("work unit pr binding %s %s: %w", b.UnitID, name, ErrEmptyField)
		}
	}
	if b.RepositoryID <= 0 {
		return fmt.Errorf("work unit pr binding %s repository_id %d: %w",
			b.UnitID, b.RepositoryID, ErrNonPositive)
	}
	if b.PRNumber <= 0 {
		return fmt.Errorf("work unit pr binding %s pr_number %d: %w",
			b.UnitID, b.PRNumber, ErrNonPositive)
	}
	if b.RecordedAt.IsZero() {
		return fmt.Errorf("work unit pr binding %s recorded_at: %w", b.UnitID, ErrMissingTimestamp)
	}
	if b.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("work unit pr binding %s recorded_at: %w", b.UnitID, ErrTimestampNotUTC)
	}
	return nil
}

type PullMergeFact struct {
	Repo           string           `json:"repo"`
	RepositoryID   int64            `json:"repository_id"`
	PRNumber       int              `json:"pr_number"`
	State          PullRequestState `json:"state"`
	Merged         bool             `json:"merged"`
	MergeCommitSHA string           `json:"merge_commit_sha,omitempty"`
	BaseRef        string           `json:"base_ref"`
	HeadSHA        string           `json:"head_sha"`
	ObservedAt     time.Time        `json:"observed_at"`
}

func (f PullMergeFact) Validate() error {
	if f.Repo == "" {
		return fmt.Errorf("pull merge fact repo: %w", ErrEmptyField)
	}
	if f.RepositoryID <= 0 {
		return fmt.Errorf("pull merge fact repository_id %d: %w", f.RepositoryID, ErrNonPositive)
	}
	if f.PRNumber <= 0 {
		return fmt.Errorf("pull merge fact pr_number %d: %w", f.PRNumber, ErrNonPositive)
	}
	if !f.State.valid() {
		return fmt.Errorf("pull merge fact %s#%d state %q: %w",
			f.Repo, f.PRNumber, f.State, ErrInvalidPullRequestState)
	}
	if f.Merged != (f.MergeCommitSHA != "") {
		return fmt.Errorf("pull merge fact %s#%d merged=%v with merge_commit_sha %q: %w",
			f.Repo, f.PRNumber, f.Merged, f.MergeCommitSHA, ErrMergeFactInconsistent)
	}
	if f.Merged && f.State != PullRequestClosed {
		return fmt.Errorf("pull merge fact %s#%d merged while %s: %w",
			f.Repo, f.PRNumber, f.State, ErrMergeFactInconsistent)
	}
	if f.BaseRef == "" {
		return fmt.Errorf("pull merge fact %s#%d base_ref: %w", f.Repo, f.PRNumber, ErrEmptyField)
	}
	if f.HeadSHA == "" {
		return fmt.Errorf("pull merge fact %s#%d head_sha: %w", f.Repo, f.PRNumber, ErrEmptyField)
	}
	if f.ObservedAt.IsZero() {
		return fmt.Errorf("pull merge fact %s#%d observed_at: %w", f.Repo, f.PRNumber, ErrMissingTimestamp)
	}
	if f.ObservedAt.Location() != time.UTC {
		return fmt.Errorf("pull merge fact %s#%d observed_at: %w", f.Repo, f.PRNumber, ErrTimestampNotUTC)
	}
	return nil
}

func (f PullMergeFact) MaterialChangeFrom(prev PullMergeFact) bool {
	f.ObservedAt = prev.ObservedAt
	return f != prev
}

type IssueStateFact struct {
	Repo              string     `json:"repo"`
	RepositoryID      int64      `json:"repository_id"`
	IssueNumber       int        `json:"issue_number"`
	State             IssueState `json:"state"`
	ClosedByCommitSHA string     `json:"closed_by_commit_sha,omitempty"`
	ObservedAt        time.Time  `json:"observed_at"`
}

func (f IssueStateFact) Validate() error {
	if f.Repo == "" {
		return fmt.Errorf("issue state fact repo: %w", ErrEmptyField)
	}
	if f.RepositoryID <= 0 {
		return fmt.Errorf("issue state fact repository_id %d: %w", f.RepositoryID, ErrNonPositive)
	}
	if f.IssueNumber <= 0 {
		return fmt.Errorf("issue state fact issue_number %d: %w", f.IssueNumber, ErrNonPositive)
	}
	if !f.State.valid() {
		return fmt.Errorf("issue state fact %s#%d state %q: %w",
			f.Repo, f.IssueNumber, f.State, ErrInvalidIssueState)
	}
	if f.ClosedByCommitSHA != "" && f.State != IssueClosed {
		return fmt.Errorf("issue state fact %s#%d closed_by_commit_sha on %s issue: %w",
			f.Repo, f.IssueNumber, f.State, ErrIssueFactInconsistent)
	}
	if f.ObservedAt.IsZero() {
		return fmt.Errorf("issue state fact %s#%d observed_at: %w", f.Repo, f.IssueNumber, ErrMissingTimestamp)
	}
	if f.ObservedAt.Location() != time.UTC {
		return fmt.Errorf("issue state fact %s#%d observed_at: %w", f.Repo, f.IssueNumber, ErrTimestampNotUTC)
	}
	return nil
}

func (f IssueStateFact) MaterialChangeFrom(prev IssueStateFact) bool {
	f.ObservedAt = prev.ObservedAt
	return f != prev
}

type WorkUnitCompletion struct {
	UnitID         WorkUnitID              `json:"unit_id"`
	Criterion      CompletionCriterionKind `json:"criterion"`
	PRNumber       int                     `json:"pr_number"`
	MergeCommitSHA string                  `json:"merge_commit_sha"`
	BoundIssue     *int                    `json:"bound_issue,omitempty"`
	RecordedAt     time.Time               `json:"recorded_at"`
}

func (c WorkUnitCompletion) Validate() error {
	if c.UnitID == "" {
		return fmt.Errorf("work unit completion unit_id: %w", ErrEmptyID)
	}
	if !c.Criterion.valid() {
		return fmt.Errorf("work unit completion %s criterion %q: %w",
			c.UnitID, c.Criterion, ErrInvalidCompletionCriterion)
	}
	if c.PRNumber <= 0 {
		return fmt.Errorf("work unit completion %s pr_number %d: %w", c.UnitID, c.PRNumber, ErrNonPositive)
	}
	if c.MergeCommitSHA == "" {
		return fmt.Errorf("work unit completion %s merge_commit_sha: %w", c.UnitID, ErrEmptyField)
	}
	if c.Criterion.requiresBoundIssue() != (c.BoundIssue != nil) {
		return fmt.Errorf("work unit completion %s criterion %s with bound_issue %v: %w",
			c.UnitID, c.Criterion, c.BoundIssue != nil, ErrCompletionInconsistent)
	}
	if c.BoundIssue != nil && *c.BoundIssue <= 0 {
		return fmt.Errorf("work unit completion %s bound_issue %d: %w", c.UnitID, *c.BoundIssue, ErrNonPositive)
	}
	if c.RecordedAt.IsZero() {
		return fmt.Errorf("work unit completion %s recorded_at: %w", c.UnitID, ErrMissingTimestamp)
	}
	if c.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("work unit completion %s recorded_at: %w", c.UnitID, ErrTimestampNotUTC)
	}
	return nil
}

func (c WorkUnitCompletion) Equal(o WorkUnitCompletion) bool {
	if c.UnitID != o.UnitID || c.Criterion != o.Criterion ||
		c.PRNumber != o.PRNumber || c.MergeCommitSHA != o.MergeCommitSHA ||
		!c.RecordedAt.Equal(o.RecordedAt) {
		return false
	}
	if (c.BoundIssue == nil) != (o.BoundIssue == nil) {
		return false
	}
	return c.BoundIssue == nil || *c.BoundIssue == *o.BoundIssue
}

func EvaluateWorkUnitCompletion(
	decl WorkUnitDeclaration,
	binding WorkUnitPRBinding,
	pull PullMergeFact,
	issue *IssueStateFact,
) (WorkUnitCompletion, bool) {
	if binding.UnitID != decl.ID {
		return WorkUnitCompletion{}, false
	}
	if pull.RepositoryID != binding.RepositoryID || pull.PRNumber != binding.PRNumber {
		return WorkUnitCompletion{}, false
	}
	if !pull.Merged || pull.MergeCommitSHA == "" {
		return WorkUnitCompletion{}, false
	}
	if pull.BaseRef != binding.BaseRef {
		return WorkUnitCompletion{}, false
	}
	if pull.HeadSHA != binding.HeadSHA {
		return WorkUnitCompletion{}, false
	}
	completion := WorkUnitCompletion{
		UnitID: decl.ID, Criterion: decl.CompletionCriterion,
		PRNumber: binding.PRNumber, MergeCommitSHA: pull.MergeCommitSHA,
		RecordedAt: pull.ObservedAt,
	}
	switch decl.CompletionCriterion {
	case CompletionBoundPRMerged:
	case CompletionBoundIssueClosedByMergedPR:
		if decl.BoundIssue == nil || issue == nil {
			return WorkUnitCompletion{}, false
		}
		if issue.RepositoryID != binding.RepositoryID || issue.IssueNumber != *decl.BoundIssue {
			return WorkUnitCompletion{}, false
		}
		if issue.State != IssueClosed || issue.ClosedByCommitSHA != pull.MergeCommitSHA {
			return WorkUnitCompletion{}, false
		}
		completion.BoundIssue = decl.BoundIssue
		completion.RecordedAt = laterOf(pull.ObservedAt, issue.ObservedAt)
	}
	if err := completion.Validate(); err != nil {
		return WorkUnitCompletion{}, false
	}
	return completion, true
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
