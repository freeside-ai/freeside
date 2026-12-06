package inference_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
)

func testBudget(calls int64) inference.Budget {
	limits := inference.Limits{Calls: calls, ComputeUnits: calls * 10_000, AttentionItems: calls, Starvation: time.Hour}
	return inference.Budget{
		Window: time.Hour, Site: limits, Project: limits, Global: limits,
		MaxCallsPerRoot: calls, MaxStarvationPerRoot: time.Hour,
	}
}

func testClient(t *testing.T, driver inference.Driver, calls int64) (*inference.Client, *advisory.Store, string) {
	return testClientWithCredential(t, driver, calls, "token-value")
}

func testClientWithCredential(
	t *testing.T, driver inference.Driver, calls int64, credential string,
) (*inference.Client, *advisory.Store, string) {
	return newTestClient(t, driver, auditedTestSites(calls), credential, 16<<10)
}

func auditedTestSites(calls int64) []inference.Site {
	sites := []inference.Site{
		inference.ClassifierSite(testBudget(calls)),
		inference.AdjudicatorSite(testBudget(calls)),
		inference.DriftAuditorSite(testBudget(calls)),
		inference.DiagnosticSite(testBudget(calls)),
		inference.DiscussionSite(testBudget(calls)),
		inference.TaskNamerSite(testBudget(calls)),
		inference.PublicationAuthorExplainSite(testBudget(calls)),
		inference.PublicationAuthorProposeSite(testBudget(calls)),
		inference.TriagerSite(testBudget(calls)),
		inference.DuplicateSearchSite(testBudget(calls)),
		inference.FollowUpFilingAuthorSite(testBudget(calls)),
	}
	for i := range sites {
		sites[i].AuditEvery = 1
	}
	return sites
}

func newTestClient(
	t *testing.T, driver inference.Driver, sites []inference.Site, credential string, maxSampleBytes int,
) (*inference.Client, *advisory.Store, string) {
	t.Helper()
	dir := t.TempDir()
	now := func() time.Time { return time.Unix(100, 0).UTC() }
	store, err := advisory.Open(filepath.Join(dir, "advisory.json"), 100, maxSampleBytes, advisory.WithClock(now))
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "ledger.json")
	client, err := inference.New(inference.Config{
		StatePath: statePath,
		Roles:     fake.Roles{Provider: "fake", Model: "test", Credential: inference.Secret(credential), Driver: driver},
		Sites:     sites, Advisory: store,
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client, store, statePath
}

func finding(severity string) domain.Finding {
	return domain.Finding{
		ID: "finding-1", RunID: "run-1", Source: "codex_local", Severity: domain.FindingSeverity(severity),
		Location: &domain.FindingLocation{Path: "main.go", StartLine: 1, EndLine: 1}, Message: "token-value should never leave", RawText: "P1 detail", CreatedAt: time.Unix(1, 0).UTC(),
	}
}

func TestAuthorRefusalDoesNotForwardArbitraryValidatorErrors(t *testing.T) {
	secret := "ghp_" + strings.Repeat("x", 36)
	driver := fake.New()
	scriptExplain(driver, `{"title":"Safe title","body":"Safe body.","reviewer_notes":null,"evidence_refs":[],"outcome_summary":"Safe summary."}`)
	dir := t.TempDir()
	claims, err := advisory.Open(filepath.Join(dir, "advisory.json"), 100, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	site := inference.PublicationAuthorExplainSite(testBudget(10))
	site.AuditEvery = 1
	site.ValidateOutput = func([]byte) error { return errors.New(secret) }
	client, err := inference.New(inference.Config{
		StatePath: filepath.Join(dir, "ledger.json"),
		Roles:     fake.Roles{Provider: "fake", Model: "test", Driver: driver},
		Sites:     []inference.Site{site}, Advisory: claims,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.AuthorPublication(t.Context(), authorInput())
	if err != nil || !result.Fallback || result.OutputRefusalReason != "" {
		t.Fatal("arbitrary validator error became a diagnostic")
	}
	entries, err := claims.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("validator rejection reached advisory storage")
	}
}

func TestClassifierAllowlistRedactionDigestAndProducer(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.ClassifierSiteID, fake.Script{Response: inference.Response{
		Output: []byte(`{"materiality":"low","confidence":"high","note":"not required"}`), ComputeUnits: 4,
	}})
	client, _, statePath := testClient(t, driver, 10)
	decision, err := client.ClassifyFinding(context.Background(), "project-1", "run-1", finding("medium"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !decision.ReducesWork || decision.RequiresAttention || decision.Fallback {
		t.Fatalf("decision = %#v", decision)
	}
	if !strings.HasPrefix(decision.Classification.Note, "producer=fake/test; ") {
		t.Fatalf("producer label absent: %q", decision.Classification.Note)
	}
	requests := driver.Requests()
	if len(requests) != 1 || requests[0].Fields["message"] != "[REDACTED] should never leave" {
		t.Fatalf("request = %#v", requests)
	}
	if requests[0].InputDigest != contentaddr.Sum(mustJSON(t, requests[0].Fields)) {
		t.Fatal("input digest does not bind outbound fields")
	}
	ledgerBody, err := os.ReadFile(statePath) //nolint:gosec // test-owned state path
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ledgerBody), requests[0].InputDigest) ||
		!strings.Contains(string(ledgerBody), `"producer":"fake/test"`) {
		t.Fatalf("call record = %s", ledgerBody)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestCallRejectsAllowlistSensitivityAndInvalidUTF8BeforeDriver(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(map[string]inference.InputField)
	}{
		{"extra", func(fields map[string]inference.InputField) {
			fields["workspace"] = inference.InputField{Value: "/tmp/repo", Sensitivity: inference.SensitivityOperational}
		}},
		{"missing", func(fields map[string]inference.InputField) { delete(fields, "message") }},
		{"sensitivity", func(fields map[string]inference.InputField) {
			fields["message"] = inference.InputField{Value: "message", Sensitivity: inference.SensitivityPublic}
		}},
		{"invalid utf8", func(fields map[string]inference.InputField) {
			fields["message"] = inference.InputField{Value: string([]byte{0xff}), Sensitivity: inference.SensitivityRepository}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			driver := fake.New()
			client, _, _ := testClient(t, driver, 10)
			fields := map[string]inference.InputField{
				"finding_id": {Value: "finding-1", Sensitivity: inference.SensitivityOperational},
				"source":     {Value: "codex_local", Sensitivity: inference.SensitivityOperational},
				"severity":   {Value: "P2", Sensitivity: inference.SensitivityOperational},
				"location":   {Value: "main.go:1", Sensitivity: inference.SensitivityRepository},
				"message":    {Value: "message", Sensitivity: inference.SensitivityRepository},
				"raw_text":   {Value: "raw", Sensitivity: inference.SensitivityRepository},
			}
			tc.mutate(fields)
			result, err := client.Call(context.Background(), inference.ClassifierSiteID, "project-1", "run-1", fields)
			if err != nil || !result.Fallback || len(driver.Requests()) != 0 {
				t.Fatalf("Call = %#v, %v; requests = %#v", result, err, driver.Requests())
			}
		})
	}
}

func TestInferenceDownAndRepeatedCallsStayBounded(t *testing.T) {
	client, _, _ := testClient(t, nil, 2)
	for call := 0; call < 4; call++ {
		decision, err := client.ClassifyFinding(context.Background(), "project-1", "run-1", finding("critical"), call+1)
		if err != nil {
			t.Fatal(err)
		}
		if !decision.Fallback || !decision.RequiresAttention {
			t.Fatalf("call %d decision = %#v", call, decision)
		}
	}
}

func TestSecretNeverRendersItsValue(t *testing.T) {
	secret := inference.Secret("credential-value")
	renderings := []string{
		fmt.Sprint(secret), fmt.Sprintf("%s", secret), fmt.Sprintf("%q", secret),
		fmt.Sprintf("%v", secret), fmt.Sprintf("%+v", secret), fmt.Sprintf("%#v", secret),
		fmt.Sprintf("%x", secret),
	}
	body, err := json.Marshal(secret)
	if err != nil {
		t.Fatal(err)
	}
	renderings = append(renderings, string(body))
	for _, rendering := range renderings {
		if strings.Contains(rendering, secret.Reveal()) {
			t.Fatalf("secret leaked through %q", rendering)
		}
	}
}

func TestUnknownSeverityAndMalformedPersistedClassificationFailProtective(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.ClassifierSiteID, fake.Script{Response: inference.Response{
		Output: []byte(`{"materiality":"low","confidence":"low","note":"uncertain"}`), ComputeUnits: 1,
	}})
	client, _, _ := testClient(t, driver, 10)
	decision, err := client.ClassifyFinding(context.Background(), "project-1", "run-1", finding("P0"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !decision.RequiresAttention {
		t.Fatalf("unknown severity decision = %#v", decision)
	}
	malformed := decision.Classification
	malformed.Confidence = "high"
	malformed.Materiality = "invented"
	if requires, err := client.EvaluateClassification(finding("critical"), malformed); err == nil || !requires {
		t.Fatalf("malformed persisted classification = requires %v, %v", requires, err)
	}
}

func TestStateDirectoryLossAfterInitializationFailsInferenceClosed(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Unix(100, 0).UTC() }
	store, err := advisory.Open(filepath.Join(dir, "advisory.json"), 20, 16<<10, advisory.WithClock(now))
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "ledger.json")
	newClient := func(driver inference.Driver) *inference.Client {
		client, err := inference.New(inference.Config{
			StatePath: statePath, Roles: fake.Roles{Provider: "fake", Model: "test", Driver: driver},
			Sites: []inference.Site{inference.ClassifierSite(testBudget(10))}, Advisory: store, Now: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	_ = newClient(nil)
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	driver := fake.New()
	driver.Script(inference.ClassifierSiteID, fake.Script{Response: inference.Response{
		Output: []byte(`{"materiality":"low","confidence":"high","note":"must not run"}`), ComputeUnits: 1,
	}})
	decision, err := newClient(driver).ClassifyFinding(context.Background(), "project-1", "run-1", finding("medium"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !decision.Fallback || len(driver.Requests()) != 0 {
		t.Fatalf("missing-ledger decision = %#v, requests = %#v", decision, driver.Requests())
	}
}

type failingAdvisory struct {
	store *advisory.Store
	fail  bool
}

func (w *failingAdvisory) Append(ctx context.Context, entry advisory.Entry) error {
	if w.fail {
		w.fail = false
		return errors.New("audit unavailable")
	}
	return w.store.Append(ctx, entry)
}
func (w *failingAdvisory) Prune(ctx context.Context) error { return w.store.Prune(ctx) }

func TestFailedRequiredAuditBlocksLaterProviderCalls(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Unix(100, 0).UTC() }
	store, err := advisory.Open(
		filepath.Join(dir, "advisory.json"), 20, 16<<10, advisory.WithClock(now),
	)
	if err != nil {
		t.Fatal(err)
	}
	writer := &failingAdvisory{store: store, fail: true}
	driver := fake.New()
	driver.Script(inference.ClassifierSiteID,
		fake.Script{Response: inference.Response{
			Output: []byte(`{"materiality":"medium","confidence":"high","note":"first"}`), ComputeUnits: 1,
		}},
		fake.Script{Response: inference.Response{
			Output: []byte(`{"materiality":"medium","confidence":"high","note":"second"}`), ComputeUnits: 1,
		}},
	)
	site := inference.ClassifierSite(testBudget(10))
	site.AuditEvery = 1
	client, err := inference.New(inference.Config{
		StatePath: filepath.Join(dir, "ledger.json"),
		Roles:     fake.Roles{Provider: "fake", Model: "test", Driver: driver},
		Sites:     []inference.Site{site}, Advisory: writer,
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ClassifyFinding(context.Background(), "project-1", "run-1", finding("medium"), 1); err == nil {
		t.Fatal("required audit failure was accepted")
	}
	second, err := client.ClassifyFinding(context.Background(), "project-1", "run-1", finding("medium"), 2)
	if err != nil || second.Fallback || len(driver.Requests()) != 2 {
		t.Fatalf("post-audit call = %#v, %v; requests = %d", second, err, len(driver.Requests()))
	}
	entries, err := store.List(context.Background())
	if err != nil || len(entries) != 1 {
		t.Fatalf("transferred audit samples = %#v, %v", entries, err)
	}
}

func TestDiscussionSiteAllowlistAdvisoryFallbackAndBudget(t *testing.T) {
	site := inference.DiscussionSite(testBudget(2))
	if site.Authority != inference.AuthorityExplain || site.MaxInputBytes != 64<<10 ||
		site.MaxOutputBytes != 8<<10 || site.FailSafe != `{"reply":""}` {
		t.Fatalf("discussion site contract = %+v", site)
	}
	wantFields := map[string]inference.Sensitivity{
		"item_type":    inference.SensitivityOperational,
		"reason":       inference.SensitivityRepository,
		"card_facts":   inference.SensitivityRepository,
		"conversation": inference.SensitivityRepository,
	}
	if len(site.Fields) != len(wantFields) {
		t.Fatalf("discussion fields = %+v", site.Fields)
	}
	for _, field := range site.Fields {
		if want, ok := wantFields[field.Name]; !ok || field.Sensitivity != want {
			t.Fatalf("discussion field = %+v", field)
		}
	}

	driver := fake.New()
	driver.Script(inference.AttentionDiscussionSiteID, fake.Script{Response: inference.Response{
		Output: []byte(`{"reply":"The recorded failure happened after the verification step."}`), ComputeUnits: 2,
	}})
	client, store, _ := testClient(t, driver, 2)
	input := inference.DiscussionInput{
		Project: "project-1", RootLineage: "run-1", ItemType: "execution_failure",
		Reason: "verification exited 1", CardFacts: `{"step":"verify"}`,
		Conversation: `{"messages":[{"author":"user","body":"What failed?"}]}`,
	}
	reply, fallback, err := client.DiscussAttentionItem(context.Background(), input)
	if err != nil || fallback || reply != "The recorded failure happened after the verification step." {
		t.Fatalf("discussion reply = %q, fallback = %t, error = %v", reply, fallback, err)
	}
	requests := driver.Requests()
	if len(requests) != 1 || len(requests[0].Fields) != len(wantFields) ||
		requests[0].Fields["item_type"] != input.ItemType ||
		requests[0].Fields["reason"] != input.Reason ||
		requests[0].Fields["card_facts"] != input.CardFacts ||
		requests[0].Fields["conversation"] != input.Conversation {
		t.Fatalf("discussion request = %#v", requests)
	}
	entries, err := store.List(context.Background())
	if err != nil || len(entries) != 2 || entries[1].Kind != "discussion_reply" ||
		entries[1].Producer != "fake/test" || entries[1].Body != reply {
		t.Fatalf("discussion advisory entries = %#v, error = %v", entries, err)
	}
	driver.Script(inference.AttentionDiscussionSiteID, fake.Script{Response: inference.Response{
		Output: []byte(fmt.Sprintf(`{"reply":"%s"}`, "ghp_"+strings.Repeat("a", 36))), ComputeUnits: 2,
	}})
	secretInput := input
	secretInput.Conversation = `{"messages":[{"author":"user","body":"Could the reply contain a credential?"}]}`
	if got, usedFallback, callErr := client.DiscussAttentionItem(context.Background(), secretInput); callErr != nil || !usedFallback || got != "" {
		t.Fatalf("credential-shaped discussion reply = %q/%t, error = %v", got, usedFallback, callErr)
	}
	entries, err = store.List(context.Background())
	if err != nil || len(entries) != 2 {
		t.Fatalf("credential-shaped advisory entries = %#v, error = %v", entries, err)
	}

	down, _, _ := testClient(t, nil, 1)
	for call := 0; call < 3; call++ {
		got, usedFallback, callErr := down.DiscussAttentionItem(context.Background(), input)
		if callErr != nil || !usedFallback || got != "" {
			t.Fatalf("fallback call %d = %q/%t, error = %v", call, got, usedFallback, callErr)
		}
	}

	auditDriver := fake.New()
	auditDriver.Script(inference.AttentionDiscussionSiteID, fake.Script{Response: inference.Response{
		Output: []byte(`{"reply":"Provider output that cannot be audited."}`), ComputeUnits: 2,
	}})
	unavailable, err := inference.New(inference.Config{
		StatePath: filepath.Join(t.TempDir(), "ledger.json"),
		Roles: fake.Roles{
			Provider: "fake", Model: "test", Credential: "token-value", Driver: auditDriver,
		},
		Sites:    []inference.Site{inference.DiscussionSite(testBudget(1))},
		Advisory: advisory.Unavailable(errors.New("advisory unavailable")),
		Now:      func() time.Time { return time.Unix(100, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, usedFallback, callErr := unavailable.DiscussAttentionItem(context.Background(), input); callErr != nil || !usedFallback || got != "" {
		t.Fatalf("advisory-unavailable fallback = %q/%t, error = %v", got, usedFallback, callErr)
	}
	if requests := auditDriver.Requests(); len(requests) != 1 {
		t.Fatalf("audit-failing provider requests = %d, want 1", len(requests))
	}
}
