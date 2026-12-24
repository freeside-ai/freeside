package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type prerequisiteFixture struct {
	stoppedSpecification
	issues    []int
	transport *plannedIssueTransport
	capturing *capturingSpecificationDriver
}

func newPrerequisiteFixture(t *testing.T, issues ...int) *prerequisiteFixture {
	t.Helper()
	f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
	transport := &plannedIssueTransport{comments: commentsPage(t)}
	f.researchTransport, f.issueTokens = transport, &fakeResearchTokens{repositoryID: 1}
	driver, capturing := newCapturingResearchDriver(t, f)
	if err := specifyfake.Script(
		driver, specificationInvocationID("specification-run", 2), 0, 0, plannedSpecification,
	); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RegisterProject(t.Context(), domain.Project{ID: "project-1", Repo: "owner/repo", RepositoryID: 1})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := SubmitSpecificationRun(t.Context(), f.store, SpecificationRunSpec{
		SpecificationRunID: "specification-run", ImplementationRunID: "implementation-run",
		ProjectID: "project-1", SourceArtifactID: f.source.ID, PolicyArtifactID: f.policyArt.ID,
		ResolvedPolicy: f.policy,
		Publication: ProductionPublication{
			Title: "Implement approved work item", Body: "Implements the operator-approved specification.",
			CommitAuthor: ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
		},
		WorkUnit: &domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged, DependsOnIssues: issues,
		},
	}); err != nil {
		t.Fatal(err)
	}
	run, err := f.run("specification-run")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.SetTaskSubmittedIssue(t.Context(), run.TaskID,
			domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 1, IssueNumber: 7})
	}); err != nil {
		t.Fatal(err)
	}
	return &prerequisiteFixture{
		stoppedSpecification: stoppedSpecification{
			f: f, e: f.newEngine(t, capturing), driver: driver,
			invocation: specificationInvocationID("specification-run", 1),
		},
		issues: issues, transport: transport, capturing: capturing,
	}
}

func (p *prerequisiteFixture) observeIssue(t *testing.T, number int, state domain.IssueState, closedBy string) {
	t.Helper()
	*p.f.now = p.f.now.Add(time.Minute)
	if err := p.f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.AppendIssueStateFact(t.Context(), domain.IssueStateFact{
			Repo: "owner/repo", RepositoryID: 1, IssueNumber: number,
			State: state, ClosedByCommitSHA: closedBy, ObservedAt: *p.f.now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (p *prerequisiteFixture) requireHeld(t *testing.T, want ...domain.UnmergedPrerequisite) {
	t.Helper()
	if _, err := reconcileSettled(t, p.e); err != nil {
		t.Fatal(err)
	}
	hold := storedRunHold(t, p.f.store, "specification-run")
	if hold == nil || hold.Reason != domain.HoldPrerequisitesUnmerged || hold.Prerequisites == nil ||
		!slices.Equal(hold.Prerequisites.Issues, want) {
		t.Fatalf("hold = %+v, want prerequisites_unmerged on %+v", hold, want)
	}
	watches, err := p.e.PrerequisiteWatches(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(watches, p.issues, func(watch PrerequisiteWatch, issue int) bool {
		return watch.Repo == "owner/repo" && watch.RepositoryID == 1 && watch.IssueNumber == issue &&
			!watch.ObservedSince.IsZero()
	}) {
		t.Fatalf("watches = %+v, want every named issue %v until launch", watches, p.issues)
	}
	p.requireNothingSpent(t)
	p.requireWIP(t, 0)
}

func (p *prerequisiteFixture) requireWIP(t *testing.T, want int) {
	t.Helper()
	if err := p.f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		got, err := tx.CountProjectWIPTasks(t.Context(), "project-1", "")
		if got != want {
			t.Fatalf("tasks counted toward the WIP cap = %d, want %d", got, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (p *prerequisiteFixture) requireNothingSpent(t *testing.T) {
	t.Helper()
	if reads := p.transport.requests.Load(); reads != 0 {
		t.Fatalf("a waiting task read its issue %d times", reads)
	}
	if err := p.f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), "specification-run")
		if err != nil {
			return err
		}
		if launched, err := taskLaunched(t.Context(), tx, run); err != nil || launched {
			t.Fatalf("a waiting task launched = %t, %v", launched, err)
		}
		_, admitted, err := tx.LookupExecutionAdmission(t.Context(), p.invocation)
		if admitted {
			t.Fatal("a waiting task was admitted")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTaskWaitsUntilEveryPrerequisiteMerges(t *testing.T) {
	t.Parallel()
	p := newPrerequisiteFixture(t, 12, 15)
	p.requireHeld(t, domain.UnmergedPrerequisite{IssueNumber: 12}, domain.UnmergedPrerequisite{IssueNumber: 15})

	p.observeIssue(t, 12, domain.IssueClosed, "cafebabe")
	p.requireHeld(t, domain.UnmergedPrerequisite{IssueNumber: 15})
	p.observeIssue(t, 12, domain.IssueOpen, "")
	p.requireHeld(t, domain.UnmergedPrerequisite{IssueNumber: 12}, domain.UnmergedPrerequisite{IssueNumber: 15})
	p.observeIssue(t, 12, domain.IssueClosed, "cafebabe")

	p.observeIssue(t, 15, domain.IssueClosed, "")
	p.requireHeld(t, domain.UnmergedPrerequisite{IssueNumber: 15, ClosedUnmerged: true})

	p.e = p.f.newEngine(t, p.capturing)
	p.requireHeld(t, domain.UnmergedPrerequisite{IssueNumber: 15, ClosedUnmerged: true})

	p.observeIssue(t, 15, domain.IssueOpen, "")
	p.observeIssue(t, 15, domain.IssueClosed, "deadbeef")
	if _, err := reconcileSettled(t, p.e); err != nil {
		t.Fatal(err)
	}
	if _, ran := p.capturing.prompt(specificationInvocationID("specification-run", 2)); !ran {
		t.Fatal("the task did not start once every prerequisite merged")
	}
	if p.transport.requests.Load() == 0 {
		t.Fatal("the released task never read its issue")
	}
	p.requireWIP(t, 1)
	p.observeIssue(t, 12, domain.IssueOpen, "")
	if _, err := reconcileSettled(t, p.e); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, p.f.store, "specification-run"); hold != nil {
		t.Fatalf("a launched task is held again: %+v", hold)
	}
	if watches, err := p.e.PrerequisiteWatches(t.Context()); err != nil || len(watches) != 0 {
		t.Fatalf("watches after launch = %+v, %v; want none", watches, err)
	}
}

func TestRetryBeforeTheFirstLaunchKeepsThePrerequisiteHold(t *testing.T) {
	t.Parallel()
	p := newPrerequisiteFixture(t, 12)
	p.requireHeld(t, domain.UnmergedPrerequisite{IssueNumber: 12})

	run, err := p.f.run("specification-run")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.e.recordSpecificationFailure(
		t.Context(), run, p.f.request(t, 1), exec.StatusFailed, "The input could not be delivered.",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := p.f.retry(t, retryReason); err != nil {
		t.Fatal(err)
	}
	p.requireHeld(t, domain.UnmergedPrerequisite{IssueNumber: 12})

	p.observeIssue(t, 12, domain.IssueClosed, "cafebabe")
	if _, err := reconcileSettled(t, p.e); err != nil {
		t.Fatal(err)
	}
	if _, ran := p.capturing.prompt(specificationInvocationID("specification-run", 2)); !ran {
		t.Fatal("the retried task did not start once its prerequisite merged")
	}
}

func TestStopEndsATaskWaitingForPrerequisites(t *testing.T) {
	t.Parallel()
	p := newPrerequisiteFixture(t, 12)
	p.requireHeld(t, domain.UnmergedPrerequisite{IssueNumber: 12})

	p.e.cancellation.runtime = TaskCancellationRuntime{
		Timeout: time.Second,
		StopRun: func(context.Context, domain.Run, []domain.ReviewRequestRecord) ([]string, error) {
			return nil, nil
		},
	}
	p.requestStop(t, *p.f.now)
	for range 2 {
		if err := p.e.ReconcileTaskCancellations(t.Context()); err != nil {
			t.Fatal(err)
		}
		p.reconcile(t, 1)
	}
	if task := p.task(t); task.Cancellation == nil || task.Cancellation.State != domain.TaskCancellationConfirmed ||
		domain.TaskWIP(task) {
		t.Fatalf("stopped task = %+v, cancellation %+v; want a confirmed stop outside WIP", task, task.Cancellation)
	}

	if watches, err := p.e.PrerequisiteWatches(t.Context()); err != nil || len(watches) != 0 {
		t.Fatalf("watches after the stop = %+v, %v; want none", watches, err)
	}

	p.observeIssue(t, 12, domain.IssueClosed, "cafebabe")
	if _, err := reconcileSettled(t, p.e); err != nil {
		t.Fatal(err)
	}
	p.requireNothingSpent(t)
}
