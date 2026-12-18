package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const plannedCommentsURL = "https://api.github.com/repositories/1/issues/7/comments?per_page=100"

func planComment(id int64, association, body string) map[string]any {
	return map[string]any{
		"id": id, "author_association": association, "body": body,
		"user": map[string]any{"login": "someone"}, "html_url": "https://github.com/owner/repo/issues/7",
	}
}

func commentsPage(t *testing.T, comments ...map[string]any) string {
	t.Helper()
	if comments == nil {
		comments = []map[string]any{}
	}
	body, err := json.Marshal(comments)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestCurrentPlanCommentID(t *testing.T) {
	t.Parallel()
	plan := implementationPlanMarker + "\nPlan for #7."
	issue := domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 1, IssueNumber: 7}
	ok := specify.ResearchSource{FinalURL: plannedCommentsURL, Status: http.StatusOK}
	withURL := func(finalURL string) specify.ResearchSource {
		source := ok
		source.FinalURL = finalURL
		return source
	}
	for _, tc := range []struct {
		name   string
		source specify.ResearchSource
		body   string
		want   int64
	}{
		{"one plan among other comments", ok, commentsPage(t,
			planComment(10, "CONTRIBUTOR", "A question."),
			planComment(11, "MEMBER", plan),
			planComment(12, "OWNER", "<!-- work-claim:v1 -->\n\n**Claim:** session, branch `feat/x`\n**Expires:** 2026-12-06T18:30Z"),
		), 11},
		{"CRLF line ending", ok, commentsPage(t, planComment(11, "OWNER", implementationPlanMarker+"\r\nPlan.")), 11},
		{"marker alone", ok, commentsPage(t, planComment(11, "COLLABORATOR", implementationPlanMarker)), 11},
		{"no comments", ok, commentsPage(t), 0},
		{"no marker", ok, commentsPage(t, planComment(11, "MEMBER", "Plan for #7.")), 0},
		{"marker not on the first line", ok, commentsPage(t, planComment(11, "MEMBER", "Plan.\n"+implementationPlanMarker)), 0},
		{"marker with leading space", ok, commentsPage(t, planComment(11, "MEMBER", " "+plan)), 0},
		{"author outside the three", ok, commentsPage(t, planComment(11, "CONTRIBUTOR", plan)), 0},
		{"two marked comments", ok, commentsPage(t, planComment(11, "MEMBER", plan), planComment(12, "OWNER", plan)), 0},
		{"another issue's comments", withURL("https://api.github.com/repositories/1/issues/8/comments?per_page=100"), commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"another repository's comments", withURL("https://api.github.com/repositories/2/issues/7/comments?per_page=100"), commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"a later page", withURL(plannedCommentsURL + "&page=2"), commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"a smaller page", withURL("https://api.github.com/repositories/1/issues/7/comments?per_page=1"), commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"GitHub's default page", withURL("https://api.github.com/repositories/1/issues/7/comments"), commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"a filtered page", withURL(plannedCommentsURL + "&since=2026-01-01T00:00:00Z"), commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"the owner/name spelling", withURL("https://api.github.com/repos/owner/repo/issues/7/comments?per_page=100"), commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"the issue itself", withURL("https://api.github.com/repositories/1/issues/7"), commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"a failed fetch", specify.ResearchSource{FinalURL: plannedCommentsURL, Status: http.StatusOK, Failure: "fetch failed"}, commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"a non-200 fetch", specify.ResearchSource{FinalURL: plannedCommentsURL, Status: http.StatusNotFound}, commentsPage(t, planComment(11, "MEMBER", plan)), 0},
		{"an undecodable body", ok, `{"message":"` + plan + `"}`, 0},
		{"a truncated body", ok, strings.TrimSuffix(commentsPage(t, planComment(11, "MEMBER", plan)), "]"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, found := currentPlanCommentID(tc.source, tc.body, issue)
			if got != tc.want || found != (tc.want != 0) {
				t.Fatalf("currentPlanCommentID = %d, %t; want %d", got, found, tc.want)
			}
		})
	}
}

type plannedIssueTransport struct {
	comments string
	requests atomic.Int64
}

func (tr *plannedIssueTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	tr.requests.Add(1)
	status, body := http.StatusNotFound, `{"message":"Not Found"}`
	if request.Header.Get("Authorization") == "Bearer "+researchTokenNeedle {
		switch request.URL.Path {
		case "/repositories/1/issues/7":
			status, body = http.StatusOK, `{"number":7,"title":"Planned work","body":"The work contract."}`
		case "/repositories/1/issues/7/comments":
			status, body = http.StatusOK, tr.comments
		}
	}
	return &http.Response{
		StatusCode: status, Request: request,
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   io.NopCloser(strings.NewReader(body)),
	}, nil
}

func plannedIssueRun(t *testing.T, comments string, second specify.Output) (specificationFixture, [][]byte) {
	t.Helper()
	f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
	f.researchTransport = &plannedIssueTransport{comments: comments}
	f.issueTokens = &fakeResearchTokens{repositoryID: 1}
	driver, capturing := newCapturingResearchDriver(t, f)
	firstID := specificationInvocationID("specification-run", 1)
	secondID := specificationInvocationID("specification-run", 2)
	if err := specifyfake.Script(driver, firstID, 0, 0, specify.Output{FetchRequests: []specify.FetchRequest{
		{URL: "https://api.github.com/repos/owner/repo/issues/7", Purpose: "read the source issue"},
		{URL: "https://api.github.com/repos/owner/repo/issues/7/comments?per_page=100", Purpose: "read the plan"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := specifyfake.Script(driver, secondID, 0, 0, second); err != nil {
		t.Fatal(err)
	}
	f.submit(t)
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
	engine := f.newEngine(t, capturing)
	for pass := 1; pass <= 2; pass++ {
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile pass %d: %v", pass, err)
		}
	}
	assertNoExecutionFailure(t, f, firstID)
	prompt, ok := capturing.prompt(secondID)
	if !ok || len(prompt.bodies) != 2 {
		t.Fatalf("second iteration prompt captured = %t with %d prior artifacts, want 2", ok, len(prompt.bodies))
	}
	return f, prompt.bodies
}

func decodePriorEnvelope(t *testing.T, body []byte) specificationPriorArtifactEnvelope {
	t.Helper()
	var envelope specificationPriorArtifactEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope
}

var plannedSpecification = specify.Output{Specification: &specify.Specification{
	Summary: "Specified from the plan.", Body: "# Specification\n\nFollow the plan.",
	Addressals: []specify.Addressal{},
}}

func TestSpecificationOfAPlannedIssueCarriesThePlanComment(t *testing.T) {
	t.Parallel()
	comments := commentsPage(t,
		planComment(10, "CONTRIBUTOR", "A question."),
		planComment(11, "MEMBER", implementationPlanMarker+"\nPlan for #7."),
	)
	f, bodies := plannedIssueRun(t, comments, plannedSpecification)
	issueBlock, commentsBlock := decodePriorEnvelope(t, bodies[0]), decodePriorEnvelope(t, bodies[1])
	if issueBlock.Role != "research" || issueBlock.PlanCommentID != 0 ||
		bytes.Contains(bodies[0], []byte("plan_comment_id")) {
		t.Fatalf("issue block = %s, want no plan_comment_id", bodies[0])
	}
	if commentsBlock.Role != "research" || commentsBlock.PlanCommentID != 11 || commentsBlock.Body != comments ||
		commentsBlock.Source == nil || commentsBlock.Source.FinalURL != plannedCommentsURL {
		t.Fatalf("comments block = %s, want plan_comment_id 11", bodies[1])
	}
	if items := f.questionItemsForRun(t, "specification-run"); len(items) != 0 {
		t.Fatalf("agent_question items = %+v, want none", items)
	}
	if _, err := f.run("implementation-run"); err != nil {
		t.Fatalf("implementation run after the planned specification: %v", err)
	}
}

func TestSpecificationOfAPlannedIssueStillAsksWhenTheSpecifierDoes(t *testing.T) {
	t.Parallel()
	comments := commentsPage(t, planComment(11, "OWNER", implementationPlanMarker+"\nRename missing.go."))
	f, bodies := plannedIssueRun(t, comments, specify.Output{Decisions: decisionsFixture()})
	if decodePriorEnvelope(t, bodies[1]).PlanCommentID != 11 {
		t.Fatalf("comments block = %s, want plan_comment_id 11", bodies[1])
	}
	items := f.questionItemsForRun(t, "specification-run")
	if len(items) != 1 || items[0].ID != domain.ItemID("question-"+string(specificationInvocationID("specification-run", 2))) {
		t.Fatalf("agent_question items = %+v, want the second invocation's question", items)
	}
	if _, err := f.run("implementation-run"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("implementation run after a question = %v, want ErrNotFound", err)
	}
}

func TestSpecificationOfAnUnplannedIssueRendersAsBefore(t *testing.T) {
	t.Parallel()
	comments := commentsPage(t, planComment(11, "CONTRIBUTOR", implementationPlanMarker+"\nPlan for #7."))
	_, bodies := plannedIssueRun(t, comments, plannedSpecification)
	for index, body := range bodies {
		if bytes.Contains(body, []byte("plan_comment_id")) {
			t.Fatalf("block %d = %s, want no plan_comment_id", index, body)
		}
	}
}

func TestSpecificationPrefetchesBoundIssueBeforeFirstModelCall(t *testing.T) {
	t.Parallel()
	registerProject := func(t *testing.T, st *store.Store) {
		t.Helper()
		if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
			return tx.RegisterProject(t.Context(), domain.Project{
				ID: "project-1", Repo: "owner/repo", RepositoryID: 1,
			})
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("bound issue skips call 1 and delivers plan_comment_id", func(t *testing.T) {
		t.Parallel()
		comments := commentsPage(t, planComment(11, "OWNER", implementationPlanMarker+"\nPlan for #7."))
		f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
		registerProject(t, f.store)
		transport := &plannedIssueTransport{comments: comments}
		f.researchTransport = transport
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		driver, capturing := newCapturingResearchDriver(t, f)
		firstID := specificationInvocationID("specification-run", 1)
		secondID := specificationInvocationID("specification-run", 2)
		if err := specifyfake.Script(driver, secondID, 0, 0, plannedSpecification); err != nil {
			t.Fatal(err)
		}
		f.submit(t)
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
		engine := f.newEngine(t, capturing)
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if _, ran := capturing.prompt(firstID); ran {
			t.Fatalf("first invocation %s ran the model; want prefetch to skip call 1", firstID)
		}
		prompt, ok := capturing.prompt(secondID)
		if !ok || len(prompt.bodies) != 2 {
			t.Fatalf("second invocation captured = %t with %d prior artifacts, want 2", ok, len(prompt.bodies))
		}
		issueBlock, commentsBlock := decodePriorEnvelope(t, prompt.bodies[0]), decodePriorEnvelope(t, prompt.bodies[1])
		if issueBlock.Role != "research" || issueBlock.PlanCommentID != 0 {
			t.Fatalf("issue block = %+v, want research without plan_comment_id", issueBlock)
		}
		if commentsBlock.Role != "research" || commentsBlock.PlanCommentID != 11 {
			t.Fatalf("comments block = %+v, want research with plan_comment_id 11", commentsBlock)
		}
		if _, err := f.run("implementation-run"); err != nil {
			t.Fatalf("implementation run after prefetched specification: %v", err)
		}
	})

	t.Run("prefetch spends none of the specifier's calls", func(t *testing.T) {
		t.Parallel()
		f := newSpecificationFixtureAllowing(t, false, 1, "https://api.github.com")
		registerProject(t, f.store)
		f.researchTransport = &plannedIssueTransport{comments: commentsPage(t)}
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		driver, capturing := newCapturingResearchDriver(t, f)
		secondID := specificationInvocationID("specification-run", 2)
		if err := specifyfake.Script(driver, secondID, 0, 0, plannedSpecification); err != nil {
			t.Fatal(err)
		}
		f.submit(t)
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
		engine := f.newEngine(t, capturing)
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if prompt, ok := capturing.prompt(secondID); !ok || len(prompt.bodies) != 2 {
			t.Fatalf("second invocation captured = %t, want the prefetched issue and comments", ok)
		}
		if _, err := f.run("implementation-run"); err != nil {
			t.Fatalf("implementation run under max_iterations 1 after a prefetch: %v", err)
		}
	})

	t.Run("an answer and a retry after a prefetch fit a two-call policy", func(t *testing.T) {
		t.Parallel()
		f := newSpecificationFixtureAllowing(t, false, 2, "https://api.github.com")
		registerProject(t, f.store)
		f.researchTransport = &plannedIssueTransport{comments: commentsPage(t)}
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		driver, capturing := newCapturingResearchDriver(t, f)
		secondID := specificationInvocationID("specification-run", 2)
		thirdID := specificationInvocationID("specification-run", 3)
		if err := specifyfake.Script(driver, secondID, 0, 0, specify.Output{Decisions: decisionsFixture()}); err != nil {
			t.Fatal(err)
		}
		if err := specifyfake.Script(driver, thirdID, 0, 0, plannedSpecification); err != nil {
			t.Fatal(err)
		}
		f.submit(t)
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
		engine := f.newEngine(t, capturing)
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		second := f.request(t, 2)
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			within, err := specificationRetryWithinBudget(t.Context(), tx, second)
			if err == nil && !within {
				t.Error("retry of the first specifier call is outside a two-call policy after a prefetch")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		f.answerQuestion(t, domain.ItemID("question-"+string(secondID)), "answer-after-prefetch", "Rename it.")
		if created, err := engine.reconcileOperatorFeedback(t.Context()); err != nil || created != 1 {
			t.Fatalf("reconcileOperatorFeedback = %d, %v, want the answer accepted", created, err)
		}
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile after the answer: %v", err)
		}
		if _, err := f.run("implementation-run"); err != nil {
			t.Fatalf("implementation run after an answered question under max_iterations 2: %v", err)
		}
	})

	t.Run("unbound work item stays on call 1 with no prefetch", func(t *testing.T) {
		t.Parallel()
		f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
		registerProject(t, f.store)
		transport := &privateIssueTransport{repositoryID: "1"}
		f.researchTransport = transport
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		driver, capturing := newCapturingResearchDriver(t, f)
		firstID := specificationInvocationID("specification-run", 1)
		if err := specifyfake.Script(driver, firstID, 0, 0, plannedSpecification); err != nil {
			t.Fatal(err)
		}
		f.submit(t)
		engine := f.newEngine(t, capturing)
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if seen := transport.requests(); len(seen) != 0 {
			t.Fatalf("unbound work item fetched %+v, want none", seen)
		}
		prompt, ok := capturing.prompt(firstID)
		if !ok || len(prompt.bodies) != 0 {
			t.Fatalf("first invocation captured = %t with %d prior artifacts, want 0", ok, len(prompt.bodies))
		}
	})

	t.Run("unavailable private issue records failure evidence without leaking token", func(t *testing.T) {
		t.Parallel()
		f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
		registerProject(t, f.store)
		f.researchTransport = &plannedIssueTransport{}
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		driver, capturing := newCapturingResearchDriver(t, f)
		secondID := specificationInvocationID("specification-run", 2)
		if err := specifyfake.Script(driver, secondID, 0, 0, plannedSpecification); err != nil {
			t.Fatal(err)
		}
		f.submit(t)
		run, err := f.run("specification-run")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
			return tx.SetTaskSubmittedIssue(t.Context(), run.TaskID,
				domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 1, IssueNumber: 404})
		}); err != nil {
			t.Fatal(err)
		}
		engine := f.newEngine(t, capturing)
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		prompt, ok := capturing.prompt(secondID)
		if !ok || len(prompt.bodies) != 2 {
			t.Fatalf("second invocation captured = %t with %d prior artifacts, want 2", ok, len(prompt.bodies))
		}
		for i, raw := range prompt.bodies {
			if strings.Contains(string(raw), researchTokenNeedle) {
				t.Fatalf("block %d leaked token", i)
			}
			env := decodePriorEnvelope(t, raw)
			if env.Body != "" || env.Source == nil || env.Source.Status != http.StatusNotFound || env.Source.Failure == "" {
				t.Fatalf("block %d = %+v, want 404 failure evidence", i, env)
			}
		}
	})

	t.Run("recovery after stored research avoids duplicate fetch", func(t *testing.T) {
		t.Parallel()
		f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
		registerProject(t, f.store)
		transport := &privateIssueTransport{repositoryID: "1"}
		f.researchTransport = transport
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		driver, capturing := newCapturingResearchDriver(t, f)
		firstID := specificationInvocationID("specification-run", 1)
		secondID := specificationInvocationID("specification-run", 2)
		if err := specifyfake.Script(driver, secondID, 0, 0, plannedSpecification); err != nil {
			t.Fatal(err)
		}
		f.submit(t)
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
		fetcher, err := specify.NewFetcherWithIssueTokens(f.store, f.blobs, transport, f.issueTokens)
		if err != nil {
			t.Fatal(err)
		}
		scope := specify.ManagedRepository{Repo: "owner/repo", RepositoryID: 1}
		for index, req := range []specify.FetchRequest{
			{URL: "https://api.github.com/repositories/1/issues/7", Purpose: "Read the bound issue before drafting the specification"},
			{URL: "https://api.github.com/repositories/1/issues/7/comments?per_page=100", Purpose: "Read the bound issue's comments before drafting the specification"},
		} {
			if _, err := fetcher.FetchOrRecordFailure(t.Context(), firstID, specificationPrefetchOrdinalBase+index, req, scope, []string{"https://api.github.com"}, 131072); err != nil {
				t.Fatal(err)
			}
		}
		before := len(transport.requests())
		engine := f.newEngine(t, capturing)
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if after := len(transport.requests()); after != before {
			t.Fatalf("recovery issued %d duplicate requests, want 0", after-before)
		}
		if _, ok := capturing.prompt(secondID); !ok {
			t.Fatalf("second invocation %s was not dispatched after recovery", secondID)
		}
	})

	t.Run("undeliverable bound issue research records input_undeliverable interpretation failure", func(t *testing.T) {
		t.Parallel()
		comments := commentsPage(t, planComment(11, "OWNER", implementationPlanMarker+"\nPlan for #7."))
		f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
		registerProject(t, f.store)
		f.researchTransport = &plannedIssueTransport{comments: comments}
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		driver, capturing := newCapturingResearchDriver(t, f)
		firstID := specificationInvocationID("specification-run", 1)
		if err := specifyfake.Script(driver, firstID, 0, 0, specify.Output{FetchRequests: []specify.FetchRequest{
			{URL: "https://api.github.com/repos/owner/repo/issues/7", Purpose: "read the source issue"},
			{URL: "https://api.github.com/repos/owner/repo/issues/7/comments?per_page=100", Purpose: "read the issue comments"},
		}}); err != nil {
			t.Fatal(err)
		}
		f.submit(t)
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
		engine := f.newEngine(t, capturing)
		engine.specification.validateDelivery = func(_ context.Context, spec exec.StartSpec) error {
			if spec.StageInputs != nil && len(spec.StageInputs.PriorArtifactDigests) > 0 {
				return errors.Join(ErrSpecificationInputUndeliverable, exec.ErrInputTooLarge)
			}
			return nil
		}
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("replay reconcile: %v", err)
		}
		failure, _ := f.item(t, specificationFailureItemID(firstID))
		requireInterpretationFailure(t, failure, domain.InterpretationFailureInputUndeliverable, firstID)
		assertSpecificationFailedWithoutImplementation(t, f, firstID)
	})

	t.Run("partial prefetch failure falls back without colliding with model research", func(t *testing.T) {
		t.Parallel()
		oversizedComments := commentsPage(t, planComment(11, "OWNER", strings.Repeat("x", 2048)))
		f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
		registerProject(t, f.store)
		f.researchTransport = &plannedIssueTransport{comments: oversizedComments}
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		driver, capturing := newCapturingResearchDriver(t, f)
		firstID := specificationInvocationID("specification-run", 1)
		if err := specifyfake.Script(driver, firstID, 0, 0, specify.Output{FetchRequests: []specify.FetchRequest{
			{URL: "https://api.github.com/repos/owner/repo/issues/7", Purpose: "read the source issue"},
			{URL: "https://api.github.com/repos/owner/repo/issues/7/comments?per_page=100", Purpose: "read the issue comments"},
		}}); err != nil {
			t.Fatal(err)
		}
		f.submit(t)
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
		engine := f.newEngine(t, capturing)
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if _, err := reconcileSettled(t, engine); err != nil {
			t.Fatalf("replay reconcile: %v", err)
		}
		failure, _ := f.item(t, specificationFailureItemID(firstID))
		requireInterpretationFailure(t, failure, domain.InterpretationFailureResearchTooLarge, firstID)
		assertSpecificationFailedWithoutImplementation(t, f, firstID)
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			_, err := tx.GetArtifact(t.Context(),
				domain.ArtifactID(fmt.Sprintf("research-%s-%d", firstID, specificationPrefetchOrdinalBase)))
			return err
		}); err != nil {
			t.Fatalf("partial prefetch artifact was not stored before fallback: %v", err)
		}
	})

	t.Run("failed prefetch is not fetched again while the first call waits", func(t *testing.T) {
		t.Parallel()
		transport := &plannedIssueTransport{
			comments: commentsPage(t, planComment(11, "OWNER", strings.Repeat("x", 2048))),
		}
		f := newSpecificationFixtureAllowing(t, false, 3, "https://api.github.com")
		registerProject(t, f.store)
		f.researchTransport = transport
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		_, capturing := newCapturingResearchDriver(t, f)
		f.submit(t)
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
		engine := f.newEngine(t, capturing)
		request := specificationRequest{
			SpecificationRunID: run.ID, ProjectID: run.ProjectID, Iteration: 1,
			InvocationID:     specificationInvocationID(run.ID, 1),
			InputArtifactIDs: []domain.ArtifactID{"work-item"},
		}
		if _, handled, err := engine.prefetchBoundIssue(t.Context(), run, request); err != nil || !handled {
			t.Fatalf("first pass = handled %t, %v; want the fetch started", handled, err)
		}
		engine.research.wait()
		fetched := transport.requests.Load()
		for pass := range 3 {
			entry, handled, err := engine.prefetchBoundIssue(t.Context(), run, request)
			if err != nil || handled || entry != nil {
				t.Fatalf("pass %d after the failure = %v, handled %t, %v; want the model path", pass, entry, handled, err)
			}
			engine.research.wait()
		}
		if again := transport.requests.Load() - fetched; again != 0 {
			t.Fatalf("a failed prefetch sent %d more requests while its first call waited, want 0", again)
		}
	})

	t.Run("restart after prefetch commit dispatches invocation 2 once without re-entering prefetch", func(t *testing.T) {
		t.Parallel()
		f := newSpecificationFixtureAllowing(t, true, 3, "https://api.github.com")
		registerProject(t, f.store)
		transport := &privateIssueTransport{repositoryID: "1"}
		f.researchTransport = transport
		f.issueTokens = &fakeResearchTokens{repositoryID: 1}
		firstID := specificationInvocationID("specification-run", 1)
		secondID := specificationInvocationID("specification-run", 2)
		f.submit(t)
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
		_, capturingBefore := newCapturingResearchDriver(t, f)
		engineBefore := f.newEngine(t, capturingBefore)
		var firstEntry store.QueueEntry
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			firstEntry, err = tx.GetOutbox(t.Context(), string(firstID))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		req, binding, err := engineBefore.loadSpecificationBinding(t.Context(), firstEntry)
		if err != nil {
			t.Fatal(err)
		}
		nextEntry, handled, err := engineBefore.prefetchBoundIssue(t.Context(), binding.run, req)
		if err != nil || !handled || nextEntry != nil {
			t.Fatalf("first prefetch call = (%v, %t, %v), want (nil, true, nil)", nextEntry, handled, err)
		}
		engineBefore.waitOffPass()
		nextEntry, handled, err = engineBefore.prefetchBoundIssue(t.Context(), binding.run, req)
		if err != nil || !handled || nextEntry == nil || nextEntry.IdempotencyKey != string(secondID) {
			t.Fatalf("second prefetch call = (%v, %t, %v), want (%s, true, nil)", nextEntry, handled, err, secondID)
		}
		beforeRestart := len(transport.requests())
		f = f.reopen(t)
		driverAfter, capturingAfter := newCapturingResearchDriver(t, f)
		if err := specifyfake.Script(driverAfter, secondID, 0, 0, plannedSpecification); err != nil {
			t.Fatal(err)
		}
		engineAfter := f.newEngine(t, capturingAfter)
		res1, err := reconcileSettled(t, engineAfter)
		if err != nil {
			t.Fatalf("reconcile after restart: %v", err)
		}
		res2, err := reconcileSettled(t, engineAfter)
		if err != nil {
			t.Fatalf("replay reconcile after restart: %v", err)
		}
		if afterRestart := len(transport.requests()); afterRestart != beforeRestart {
			t.Fatalf("restart issued %d research requests, want 0", afterRestart-beforeRestart)
		}
		if res1.InvocationsStarted != 1 || res2.InvocationsStarted != 0 {
			t.Fatalf("invocations started = %d then %d, want 1 then 0", res1.InvocationsStarted, res2.InvocationsStarted)
		}
		if _, ran := capturingAfter.prompt(firstID); ran {
			t.Fatalf("first invocation %s ran after restart", firstID)
		}
		if prompt, ok := capturingAfter.prompt(secondID); !ok || len(prompt.bodies) != 2 {
			t.Fatalf("second invocation captured = %t with %d prior artifacts, want 2", ok, len(prompt.bodies))
		}
		reloaded, err := f.run("specification-run")
		if err != nil {
			t.Fatal(err)
		}
		stage, ok := findSpecificationStage(reloaded)
		if !ok || len(stage.Attempts) != 1 || stage.Attempts[0].InvocationID != secondID {
			t.Fatalf("specification attempts = %+v, want one attempt for %s", stage.Attempts, secondID)
		}
	})
}
