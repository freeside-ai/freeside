package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func intPtr(n int) *int { return &n }

func validCaptureFixture() (domain.WorkUnitDeclaration, domain.WorkUnitPRBinding, domain.PullMergeFact, domain.IssueStateFact) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	decl := domain.WorkUnitDeclaration{
		ID: domain.WorkUnitIDForRun("run-1"), RunID: "run-1", ProjectID: "project-1",
		CompletionCriterion: domain.CompletionBoundIssueClosedByMergedPR,
		BoundIssue:          intPtr(443),
		DependsOnIssues:     []int{440, 442},
		DeclaredPaths:       []string{"daemon/", "devlog/"},
		ContractSerialized:  true,
		DeclaredAt:          ts,
	}
	binding := domain.WorkUnitPRBinding{
		UnitID: decl.ID, Repo: "owner/repo", RepositoryID: 84958515,
		PRNumber: 450, BaseRef: "main", HeadSHA: "cafebabe",
		RecordedAt: ts.Add(time.Hour),
	}
	pull := domain.PullMergeFact{
		Repo: "owner/repo", RepositoryID: 84958515, PRNumber: 450,
		State: domain.PullRequestClosed, Merged: true,
		MergeCommitSHA: "deadbeef", BaseRef: "main", HeadSHA: "cafebabe",
		ObservedAt: ts.Add(2 * time.Hour),
	}
	issue := domain.IssueStateFact{
		Repo: "owner/repo", RepositoryID: 84958515, IssueNumber: 443,
		State: domain.IssueClosed, ClosedByCommitSHA: "deadbeef",
		ObservedAt: ts.Add(2 * time.Hour),
	}
	return decl, binding, pull, issue
}

func TestWorkUnitDeclarationValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*domain.WorkUnitDeclaration)
		wantErr error
	}{
		{"underived id", func(d *domain.WorkUnitDeclaration) { d.ID = "workunit-other" }, domain.ErrWorkUnitInconsistent},
		{"zero criterion", func(d *domain.WorkUnitDeclaration) { d.CompletionCriterion = "" }, domain.ErrInvalidCompletionCriterion},
		{"issue criterion without bound issue", func(d *domain.WorkUnitDeclaration) { d.BoundIssue = nil }, domain.ErrWorkUnitInconsistent},
		{"unsorted dependencies", func(d *domain.WorkUnitDeclaration) { d.DependsOnIssues = []int{442, 440} }, domain.ErrDependenciesNotCanonical},
		{"duplicate dependencies", func(d *domain.WorkUnitDeclaration) { d.DependsOnIssues = []int{440, 440} }, domain.ErrDependenciesNotCanonical},
		{"unsorted declared paths", func(d *domain.WorkUnitDeclaration) { d.DeclaredPaths = []string{"devlog/", "daemon/"} }, domain.ErrDeclaredPathsNotCanonical},
		{"duplicate declared paths", func(d *domain.WorkUnitDeclaration) { d.DeclaredPaths = []string{"daemon/", "daemon/"} }, domain.ErrDeclaredPathsNotCanonical},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decl, _, _, _ := validCaptureFixture()
			tc.mutate(&decl)
			if err := decl.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
	t.Run("pr-merged criterion allows an absent bound issue", func(t *testing.T) {
		decl, _, _, _ := validCaptureFixture()
		decl.CompletionCriterion = domain.CompletionBoundPRMerged
		decl.BoundIssue = nil
		if err := decl.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
	})
}

func TestNewWorkUnitDeclarationStampsUTC(t *testing.T) {
	local := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("PST", -8*3600))
	decl, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundPRMerged,
	}, "run-1", "project-1", local)
	if err != nil {
		t.Fatal(err)
	}
	if decl.DeclaredAt.Location() != time.UTC {
		t.Fatalf("DeclaredAt location = %v, want UTC", decl.DeclaredAt.Location())
	}
	if decl.ID != domain.WorkUnitIDForRun("run-1") {
		t.Fatalf("ID = %q, want derived from run", decl.ID)
	}
}

func TestReadyItemPRBindingValidate(t *testing.T) {
	valid := domain.ReadyItemPRBinding{
		ItemID: "item-ready-1", RunID: "run-1", ProducingInvocationID: "inv-1",
		PublicationInvocationID: "publish-production-run-1",
		PublicationIdentity:     "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Repo:                    "owner/repo",
		RepositoryID:            84958515, PRNumber: 450, BaseRef: "main",
		HeadSHA: "cafebabe", RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid binding: %v", err)
	}
	invalid := valid
	invalid.PublicationIdentity = "bad"
	if err := invalid.Validate(); !errors.Is(err, domain.ErrEmptyField) {
		t.Fatalf("Validate() = %v, want %v", err, domain.ErrEmptyField)
	}
}

func TestPullMergeFactValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*domain.PullMergeFact)
		wantErr error
	}{
		{"zero state", func(f *domain.PullMergeFact) { f.State = "" }, domain.ErrInvalidPullRequestState},
		{"merged without commit", func(f *domain.PullMergeFact) { f.MergeCommitSHA = "" }, domain.ErrMergeFactInconsistent},
		{"commit without merged", func(f *domain.PullMergeFact) { f.Merged = false }, domain.ErrMergeFactInconsistent},
		{"merged while open", func(f *domain.PullMergeFact) { f.State = domain.PullRequestOpen }, domain.ErrMergeFactInconsistent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, pull, _ := validCaptureFixture()
			tc.mutate(&pull)
			if err := pull.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
	t.Run("open unmerged is valid", func(t *testing.T) {
		_, _, pull, _ := validCaptureFixture()
		pull.State = domain.PullRequestOpen
		pull.Merged = false
		pull.MergeCommitSHA = ""
		if err := pull.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
	})
}

func TestIssueStateFactValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*domain.IssueStateFact)
		wantErr error
	}{
		{"zero state", func(f *domain.IssueStateFact) { f.State = "" }, domain.ErrInvalidIssueState},
		{"closing commit on open issue", func(f *domain.IssueStateFact) { f.State = domain.IssueOpen }, domain.ErrIssueFactInconsistent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, issue := validCaptureFixture()
			tc.mutate(&issue)
			if err := issue.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
	t.Run("closed without closing commit is valid", func(t *testing.T) {
		_, _, _, issue := validCaptureFixture()
		issue.ClosedByCommitSHA = ""
		if err := issue.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
	})
}

func TestWorkUnitCompletionValidate(t *testing.T) {
	decl, binding, pull, issue := validCaptureFixture()
	completion, ok := domain.EvaluateWorkUnitCompletion(decl, binding, pull, &issue)
	if !ok {
		t.Fatal("fixture did not evaluate as completed")
	}
	cases := []struct {
		name    string
		mutate  func(*domain.WorkUnitCompletion)
		wantErr error
	}{
		{"zero criterion", func(c *domain.WorkUnitCompletion) { c.Criterion = "" }, domain.ErrInvalidCompletionCriterion},
		{"issue criterion without bound issue", func(c *domain.WorkUnitCompletion) { c.BoundIssue = nil }, domain.ErrCompletionInconsistent},
		{"pr-merged criterion smuggling an issue", func(c *domain.WorkUnitCompletion) {
			c.Criterion = domain.CompletionBoundPRMerged
		}, domain.ErrCompletionInconsistent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mutated := completion
			tc.mutate(&mutated)
			if err := mutated.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestEvaluateWorkUnitCompletion(t *testing.T) {
	t.Run("bound issue closed by merged PR completes", func(t *testing.T) {
		decl, binding, pull, issue := validCaptureFixture()
		completion, ok := domain.EvaluateWorkUnitCompletion(decl, binding, pull, &issue)
		if !ok {
			t.Fatal("EvaluateWorkUnitCompletion = false, want completed")
		}
		if completion.UnitID != decl.ID || completion.PRNumber != 450 ||
			completion.MergeCommitSHA != "deadbeef" ||
			completion.BoundIssue == nil || *completion.BoundIssue != 443 {
			t.Fatalf("completion coordinates do not restate the satisfying observation: %+v", completion)
		}
		if err := completion.Validate(); err != nil {
			t.Fatalf("completion invalid: %v", err)
		}
		if !completion.RecordedAt.Equal(issue.ObservedAt) && !completion.RecordedAt.Equal(pull.ObservedAt) {
			t.Fatalf("RecordedAt %v is neither satisfying observation", completion.RecordedAt)
		}
	})
	t.Run("bound PR merged criterion completes without issue state", func(t *testing.T) {
		decl, binding, pull, _ := validCaptureFixture()
		decl.CompletionCriterion = domain.CompletionBoundPRMerged
		decl.BoundIssue = nil
		completion, ok := domain.EvaluateWorkUnitCompletion(decl, binding, pull, nil)
		if !ok {
			t.Fatal("EvaluateWorkUnitCompletion = false, want completed")
		}
		if completion.BoundIssue != nil {
			t.Fatalf("pr-merged completion carries a bound issue: %+v", completion)
		}
	})

	notCompleted := []struct {
		name   string
		mutate func(*domain.WorkUnitDeclaration, *domain.WorkUnitPRBinding, *domain.PullMergeFact, *domain.IssueStateFact) *domain.IssueStateFact
	}{
		{"partial: PR merged but bound issue still open", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, _ *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			issue.State = domain.IssueOpen
			issue.ClosedByCommitSHA = ""
			return issue
		}},
		{"partial: issue closed manually, not by the merge", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, _ *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			issue.ClosedByCommitSHA = ""
			return issue
		}},
		{"partial: issue closed by a different commit", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, _ *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			issue.ClosedByCommitSHA = "0ther5ha"
			return issue
		}},
		{"partial: issue state never observed", func(*domain.WorkUnitDeclaration, *domain.WorkUnitPRBinding, *domain.PullMergeFact, *domain.IssueStateFact) *domain.IssueStateFact {
			return nil
		}},
		{"stacked: merged into a base other than the admitted one", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, pull *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			pull.BaseRef = "feat/base-feature"
			return issue
		}},
		{"unadmitted: merged after the head moved past the recorded binding", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, pull *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			pull.HeadSHA = "0ther5ha"
			return issue
		}},
		{"related: a different PR merged", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, pull *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			pull.PRNumber = 451
			return issue
		}},
		{"related: same PR number in a different repository", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, pull *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			pull.RepositoryID = 999
			return issue
		}},
		{"related: issue closed in a different repository", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, _ *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			issue.RepositoryID = 999
			return issue
		}},
		{"related: a different issue closed by the merge", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, _ *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			issue.IssueNumber = 999
			return issue
		}},
		{"not merged: PR closed without merging", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, pull *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			pull.Merged = false
			pull.MergeCommitSHA = ""
			return issue
		}},
		{"not merged: PR still open", func(_ *domain.WorkUnitDeclaration, _ *domain.WorkUnitPRBinding, pull *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			pull.State = domain.PullRequestOpen
			pull.Merged = false
			pull.MergeCommitSHA = ""
			return issue
		}},
		{"foreign binding: record belongs to another unit", func(decl *domain.WorkUnitDeclaration, binding *domain.WorkUnitPRBinding, _ *domain.PullMergeFact, issue *domain.IssueStateFact) *domain.IssueStateFact {
			binding.UnitID = domain.WorkUnitIDForRun("run-2")
			return issue
		}},
	}
	for _, tc := range notCompleted {
		t.Run(tc.name, func(t *testing.T) {
			decl, binding, pull, issue := validCaptureFixture()
			issueArg := tc.mutate(&decl, &binding, &pull, &issue)
			if _, ok := domain.EvaluateWorkUnitCompletion(decl, binding, pull, issueArg); ok {
				t.Fatal("EvaluateWorkUnitCompletion = completed, want not completed")
			}
		})
	}
}

func TestCaptureFactMaterialChange(t *testing.T) {
	_, _, pull, issue := validCaptureFixture()
	laterPull := pull
	laterPull.ObservedAt = pull.ObservedAt.Add(15 * time.Minute)
	if laterPull.MaterialChangeFrom(pull) {
		t.Fatal("an instant-only difference must not be material")
	}
	laterPull.State = domain.PullRequestOpen
	laterPull.Merged = false
	laterPull.MergeCommitSHA = ""
	if !laterPull.MaterialChangeFrom(pull) {
		t.Fatal("a state change must be material")
	}
	laterIssue := issue
	laterIssue.ObservedAt = issue.ObservedAt.Add(15 * time.Minute)
	if laterIssue.MaterialChangeFrom(issue) {
		t.Fatal("an instant-only difference must not be material")
	}
	laterIssue.ClosedByCommitSHA = "0ther5ha"
	if !laterIssue.MaterialChangeFrom(issue) {
		t.Fatal("a closing-commit change must be material")
	}
}

func TestCanonicalDeclaredPathsSortsAndDeduplicates(t *testing.T) {
	policy := domain.ResolvedPolicy{Keys: []domain.PolicyKey{{Key: "paths", Value: " devlog/, daemon/,,daemon/ "}}}
	if got := domain.CanonicalDeclaredPaths(policy); strings.Join(got, ",") != "daemon/,devlog/" {
		t.Fatalf("CanonicalDeclaredPaths() = %q, want [daemon/ devlog/]", got)
	}
	if got := domain.CanonicalDeclaredPaths(domain.ResolvedPolicy{}); got != nil {
		t.Fatalf("CanonicalDeclaredPaths() without a paths key = %q, want nil", got)
	}
}

func TestNewWorkUnitDeclarationStoresEmptyCollectionsAsNil(t *testing.T) {
	decl, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundPRMerged, DependsOnIssues: []int{}, DeclaredPaths: []string{},
	}, "run-1", "project-1", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if decl.DependsOnIssues != nil || decl.DeclaredPaths != nil {
		t.Fatalf("declaration = %+v, want nil collections so a stored replay compares equal", decl)
	}
}
