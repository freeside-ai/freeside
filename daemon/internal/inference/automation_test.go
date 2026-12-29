package inference_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
)

func TestAutomationAnswerBindsOnlySuppliedAdvice(t *testing.T) {
	facts := "sha256:" + strings.Repeat("a", 64)
	question := inference.AutomationQuestion{Facts: domain.Digest(facts), Choices: map[string]string{"tracker": "Inspect tracker"}, Evidence: map[string]string{"candidate": "merged"}}
	answer := `{"kind":"cleanup","name":"tracker","evidence":"candidate","facts":"` + facts + `"}`
	for _, bad := range []string{
		answer + answer, strings.Replace(answer, "tracker", "rm -rf /", 1), strings.Replace(answer, "tracker", "unknown", 1), strings.Replace(answer, "candidate", "other", 1),
		strings.Replace(answer, "cleanup", "repair", 1), strings.Replace(answer, facts, "sha256:"+strings.Repeat("b", 64), 1),
		strings.Replace(answer, "{", `{"approved":true,`, 1), strings.Replace(answer, "{", `{"name":"other",`, 1),
	} {
		if _, err := question.Answer(inference.CleanupSiteID, []byte(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	question.Choices["other"] = "Another repair"
	if _, err := question.Answer(inference.IntegrationSiteID, []byte(strings.Replace(answer, "cleanup", "repair", 1))); err == nil {
		t.Fatal("ambiguous repair")
	}
	if _, err := question.Answer(inference.IntegrationSiteID, []byte(fake.AutomationJudgment(map[string]string{"facts": facts}))); err != nil {
		t.Fatal(err)
	}
}

type canceledAdvisor struct{ delay time.Duration }

func (d canceledAdvisor) Complete(ctx context.Context, r inference.Request, _ inference.Secret) (inference.Response, error) {
	<-ctx.Done()
	time.Sleep(d.delay)
	return inference.Response{
		Observed: inference.Observed{OutputTokens: 17},
		Output:   []byte(fake.AutomationJudgment(r.Fields)),
	}, nil
}

func TestAutomationCancellationKeepsUsageAndDiscardsAdvice(t *testing.T) {
	for _, delay := range []time.Duration{time.Second, 5 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			site := inference.IntegrationSite(testBudget(10))
			client, _ := waitClient(t, fake.Roles{Provider: "fake", Model: "test", Driver: canceledAdvisor{delay}}, site)
			id := domain.Digest("sha256:" + strings.Repeat("a", 64))
			q := inference.AutomationQuestion{Facts: id, Policy: "base", Guidance: "[]", Evidence: map[string]string{"candidate": "head"}}
			scope := domain.AutomationScope{Project: "project", RepositoryID: 1, Role: domain.LandApprovedPRs}
			var record, lateRecord string
			var lateTokens int64
			q.RecordLateUsage = func(_ context.Context, key string, tokens int64) error {
				lateRecord, lateTokens = key, tokens
				return nil
			}
			result, err := client.AskAutomation(t.Context(), site.ID, scope, id, q, func(_ context.Context, _ domain.WardlessAdmission, _ domain.UsagePoolID, key string) error {
				record = key
				return nil
			})
			if err != nil || !result.Fallback || result.Reason != inference.FallbackDeadlineExceeded {
				t.Fatal("accepted late answer", result, err)
			}
			if delay == time.Second && (result.OutputTokens == nil || *result.OutputTokens != 17) {
				t.Fatal("lost measured failure")
			}
			time.Sleep(delay)
			synctest.Wait()
			if delay == 5*time.Second && (record != lateRecord || lateTokens != 17) {
				t.Fatal("late usage disconnected from occurrence")
			}
			if usage := client.AutomationUsage(record, id); usage == nil || *usage != 17 {
				t.Fatal("lost late usage")
			}
		})
	}
}

func TestAutomationDemandPreservesOrdinaryCapacityAndFailureUsage(t *testing.T) {
	budget := testBudget(6)
	driver := fake.New()
	ordinary := inference.DiscussionSite(budget)
	client, _ := waitClient(t, fake.Roles{Provider: "fake", Model: "test", Driver: driver}, inference.IntegrationSite(budget), ordinary)
	driver.Script(inference.IntegrationSiteID,
		fake.Script{Response: inference.Response{Observed: inference.Observed{OutputTokens: 12}}, Err: errors.New("failed")},
		fake.Script{Response: inference.Response{Observed: inference.Observed{ZeroMeasured: true}}, Err: errors.New("failed")},
		fake.Script{Err: errors.New("unknown")})
	driver.Script(ordinary.ID, fake.Script{Response: inference.Response{Output: []byte(waitDiscussionOutput)}})
	id := domain.Digest("sha256:" + strings.Repeat("a", 64))
	q := inference.AutomationQuestion{Facts: id, Policy: "base", Guidance: "[]", Evidence: map[string]string{"candidate": "head"}}
	if _, err := client.Call(t.Context(), inference.IntegrationSiteID, "project", string(id), nil); !errors.Is(err, inference.ErrInvalidAdvice) {
		t.Fatal("unguarded call", err)
	}
	for i := range 12 {
		result, err := client.AskAutomation(t.Context(), inference.IntegrationSiteID, domain.AutomationScope{Project: "project", RepositoryID: 1, Role: domain.LandApprovedPRs}, id, q, func(context.Context, domain.WardlessAdmission, domain.UsagePoolID, string) error { return nil })
		if err != nil || !result.Fallback || i >= 3 && result.Reason != inference.FallbackBudgetExhausted {
			t.Fatalf("call %d: %+v %v", i, result, err)
		}
		var want int64
		if i == 0 {
			want = 12
		}
		if i < 2 && (result.OutputTokens == nil || *result.OutputTokens != want) || i >= 2 && result.OutputTokens != nil {
			t.Fatal("wrong usage", i)
		}
	}
	answered(t, "ordinary", <-startCall(t.Context(), client, ordinary, "project"))
	if len(driver.Requests()) != 4 {
		t.Fatal("incorrect budget")
	}
}
