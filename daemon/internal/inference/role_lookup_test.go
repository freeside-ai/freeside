package inference_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
)

type roleHealth struct {
	mu       sync.Mutex
	unbound  map[domain.RoleName]string
	resolved map[domain.RoleName]int
	disabled []string
	loaded   int
}

func newRoleHealth() *roleHealth {
	return &roleHealth{unbound: map[domain.RoleName]string{}, resolved: map[domain.RoleName]int{}}
}

func (h *roleHealth) RoleUnbound(_ context.Context, role domain.RoleName, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unbound[role] = reason
}

func (h *roleHealth) RoleResolved(_ context.Context, role domain.RoleName) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.resolved[role]++
}

func (h *roleHealth) LedgerDisabled(_ context.Context, cause string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disabled = append(h.disabled, cause)
}

func (h *roleHealth) LedgerLoaded(_ context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loaded++
}

func budgetedSites() []inference.Site {
	budget := testBudget(10)
	return []inference.Site{
		inference.DiagnosticSite(budget), inference.TaskNamerSite(budget),
		inference.PublicationAuthorExplainSite(budget), inference.PublicationAuthorProposeSite(budget),
		inference.ClassifierSite(budget), inference.AdjudicatorSite(budget),
		inference.DriftAuditorSite(budget), inference.DiscussionSite(budget),
		inference.TriagerSite(budget), inference.DuplicateSearchSite(budget),
		inference.FollowUpFilingAuthorSite(budget),
	}
}

func lookupClient(
	t *testing.T, roles inference.RoleSource, health inference.HealthReporter, sites []inference.Site,
) (*inference.Client, string) {
	t.Helper()
	dir := t.TempDir()
	now := func() time.Time { return time.Unix(100, 0).UTC() }
	store, err := advisory.Open(filepath.Join(dir, "advisory.json"), 100, 16<<10, advisory.WithClock(now))
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "ledger.json")
	client, err := inference.New(inference.Config{
		StatePath: statePath, Roles: roles, Health: health, Sites: sites, Advisory: store, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client, statePath
}

func siteFields(site inference.Site) map[string]inference.InputField {
	fields := map[string]inference.InputField{}
	for _, policy := range site.Fields {
		fields[policy.Name] = inference.InputField{Value: "data", Sensitivity: policy.Sensitivity}
	}
	return fields
}

func ledgerCalls(t *testing.T, statePath string) []json.RawMessage {
	t.Helper()
	body, err := os.ReadFile(statePath) //nolint:gosec // test-owned state path
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Calls []json.RawMessage `json:"calls"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatal(err)
	}
	return state.Calls
}

type recordedIdentity struct {
	Admission struct {
		Role domain.RoleName `json:"role"`
	} `json:"admission"`
	CredentialSource string `json:"credential_source"`
	Observed         *struct {
		ModelID         *string `json:"model_id"`
		ServingOperator *string `json:"serving_operator"`
		OutputTokens    int64   `json:"output_tokens"`
	} `json:"observed"`
	Independence []struct {
		WritingRole domain.RoleName `json:"writing_role"`
		Lineage     string          `json:"lineage"`
	} `json:"independence"`
}

func onlyIdentity(t *testing.T, statePath string) recordedIdentity {
	t.Helper()
	calls := ledgerCalls(t, statePath)
	if len(calls) != 1 {
		t.Fatalf("ledger holds %d call records, want 1", len(calls))
	}
	var record struct {
		Identity *recordedIdentity `json:"identity"`
	}
	if err := json.Unmarshal(calls[0], &record); err != nil || record.Identity == nil {
		t.Fatalf("call record carries no identity: %s (%v)", calls[0], err)
	}
	return *record.Identity
}

const unboundReason = inference.FallbackRoleUnbound

func TestUnboundRoleReturnsEverySiteFailSafe(t *testing.T) {
	causes := []struct {
		name   string
		edit   func(domain.RoleName, *inference.RoleCall) error
		reason string
	}{
		{"no line", func(domain.RoleName, *inference.RoleCall) error {
			return errors.New("the lineup has no line for it")
		}, "the lineup has no line for it"},
		{"admission refused", func(_ domain.RoleName, call *inference.RoleCall) error {
			audit := *call.LaunchProof
			audit.HarnessBuild = "claude-code 9.9.9"
			call.LaunchProof = &audit
			return nil
		}, "audit covers harness build"},
	}
	for _, site := range budgetedSites() {
		for _, cause := range causes {
			t.Run(site.ID+"/"+cause.name, func(t *testing.T) {
				driver := fake.New()
				health := newRoleHealth()
				client, statePath := lookupClient(t, fake.Roles{
					Provider: "fake", Model: "test", Driver: driver, Edit: cause.edit,
				}, health, []inference.Site{site})
				result, err := client.Call(context.Background(), site.ID, "project-1", "run-1", siteFields(site))
				if err != nil {
					t.Fatal(err)
				}
				if !result.Fallback || !bytes.Equal(result.Output, []byte(site.FailSafe)) ||
					result.Reason != unboundReason || result.Producer != "unavailable/unbound" || result.Identity != nil {
					t.Fatalf("result = %+v, want the %s fail-safe", result, site.ID)
				}
				if requests := driver.Requests(); len(requests) != 0 {
					t.Fatalf("an unbound role reached the driver: %+v", requests)
				}
				if calls := ledgerCalls(t, statePath); len(calls) != 0 {
					t.Fatalf("an unbound role reserved a call: %s", calls)
				}
				role, _ := domain.RoleForSite(site.ID)
				if reason := health.unbound[role]; !strings.Contains(reason, cause.reason) || health.resolved[role] != 0 {
					t.Fatalf("health for %s: unbound %q, resolved %d", role, reason, health.resolved[role])
				}
			})
		}
	}
}

func TestClientAdmitsWhatTheSourceReturns(t *testing.T) {
	other := domain.Digest(contentaddr.Sum([]byte("another")))
	tests := []struct {
		name string
		edit func(*inference.RoleCall)
	}{
		{"prompt bytes differ from their digest", func(call *inference.RoleCall) { call.Prompt.Body = []byte("swapped") }},
		{"line names another prompt name", func(call *inference.RoleCall) { call.Line.PromptName = "another" }},
		{"line names another prompt digest", func(call *inference.RoleCall) { call.Line.PromptDigest = other }},
		{"line names another model", func(call *inference.RoleCall) { call.Line.Names.Model = "another" }},
		{"no launch proof", func(call *inference.RoleCall) { call.LaunchProof = nil }},
		{"launch proof for another adapter", func(call *inference.RoleCall) {
			audit := *call.LaunchProof
			audit.AdapterDigest = other
			call.LaunchProof = &audit
		}},
		{"selection edited after sealing", func(call *inference.RoleCall) { call.Selection.ModelID = "swapped" }},
		{"route edited after sealing", func(call *inference.RoleCall) { call.Route.ServiceOperator = "swapped" }},
		{"adapter of another selection", func(call *inference.RoleCall) { call.Adapter.Digest = other }},
		{"generation never persisted", func(call *inference.RoleCall) { call.Generation.Ordinal = 0 }},
		{"generation of another enrollment", func(call *inference.RoleCall) { call.Generation.EnrollmentID = "another" }},
		{"lineup revision malformed", func(call *inference.RoleCall) { call.LineupRevision = "sha256:short" }},
		{"unknown credential source", func(call *inference.RoleCall) { call.CredentialSource = "operator_file" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			driver := fake.New()
			health := newRoleHealth()
			site := inference.PublicationAuthorProposeSite(testBudget(10))
			client, statePath := lookupClient(t, fake.Roles{
				Provider: "fake", Model: "test", Driver: driver,
				Edit: func(_ domain.RoleName, call *inference.RoleCall) error { tc.edit(call); return nil },
			}, health, []inference.Site{site})
			result, err := client.Call(context.Background(), site.ID, "project-1", "run-1", siteFields(site))
			if err != nil || !result.Fallback || result.Reason != unboundReason || result.Identity != nil {
				t.Fatalf("result = %+v, %v", result, err)
			}
			if len(driver.Requests()) != 0 || len(ledgerCalls(t, statePath)) != 0 {
				t.Fatal("a refused admission reached the driver or the ledger")
			}
			if health.unbound[domain.RolePublicationAuthor] == "" {
				t.Fatal("the refusal was not reported")
			}
		})
	}
}

func TestCallRecordGolden(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
		Output: []byte(acceptedAdjudicatorOutput), ComputeUnits: 4,
		Observed: inference.Observed{ModelID: "observed-model", OutputTokens: 4},
	}})
	roles := fake.Roles{
		Provider: "fake", Model: "claude-test", Credential: "token-value", Driver: driver,
		WriterLineage: map[domain.RoleName]string{domain.RoleImplementer: "anthropic"},
	}
	site := inference.AdjudicatorSite(testBudget(10))
	client, statePath := lookupClient(t, roles, nil, []inference.Site{site})
	entries, err := client.AdjudicateFindings(context.Background(), "project-1", "run-1", adjudicatorInput())
	if err != nil || len(entries) != 1 {
		t.Fatalf("AdjudicateFindings = %+v, %v", entries, err)
	}
	calls := ledgerCalls(t, statePath)
	if len(calls) != 1 {
		t.Fatalf("ledger holds %d call records, want 1", len(calls))
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, calls[0], "", "  "); err != nil {
		t.Fatal(err)
	}
	indented.WriteByte('\n')
	golden.Assert(t, "call_record_v4", indented.Bytes())

	reopened, err := inference.New(inference.Config{
		StatePath: statePath, Roles: roles, Sites: []inference.Site{site},
		Advisory: advisory.Unavailable(errors.New("unused")),
		Now:      func() time.Time { return time.Unix(101, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := reopened.Call(context.Background(), site.ID, "project-1", "run-2", siteFields(site))
	if err != nil || result.Identity == nil {
		t.Fatalf("a ledger holding the golden record refused a later call: %+v, %v", result, err)
	}
}

func TestIndependenceIsRecordedAndNeverGates(t *testing.T) {
	record := func(site inference.Site, writers map[domain.RoleName]string) recordedIdentity {
		t.Helper()
		driver := fake.New()
		client, statePath := lookupClient(t, fake.Roles{
			Provider: "fake", Model: "claude-test", Driver: driver, WriterLineage: writers,
		}, nil, []inference.Site{site})
		if _, err := client.Call(context.Background(), site.ID, "project-1", "run-1", siteFields(site)); err != nil {
			t.Fatal(err)
		}
		if len(driver.Requests()) != 1 {
			t.Fatal("the call did not run")
		}
		return onlyIdentity(t, statePath)
	}
	lineages := func(identity recordedIdentity) string {
		var out []string
		for _, entry := range identity.Independence {
			out = append(out, string(entry.WritingRole)+"="+entry.Lineage)
		}
		return strings.Join(out, ",")
	}
	for _, site := range []inference.Site{
		inference.AdjudicatorSite(testBudget(10)), inference.DriftAuditorSite(testBudget(10)),
	} {
		same := record(site, map[domain.RoleName]string{
			domain.RoleImplementer: "anthropic", domain.RoleRemediator: "openai",
		})
		if got := lineages(same); got != "implementer=matched,remediator=differed" {
			t.Fatalf("%s independence = %q", site.ID, got)
		}
		if same.CredentialSource != "enrollment" {
			t.Fatalf("%s credential_source = %q", site.ID, same.CredentialSource)
		}
		if got := lineages(record(site, map[domain.RoleName]string{domain.RoleRemediator: ""})); got != "implementer=unknown,remediator=unknown" {
			t.Fatalf("%s independence with no writer lineage = %q", site.ID, got)
		}
	}
	if identity := record(inference.ClassifierSite(testBudget(10)), map[domain.RoleName]string{
		domain.RoleImplementer: "anthropic",
	}); identity.Independence != nil {
		t.Fatalf("a call that judges no written work recorded independence: %+v", identity.Independence)
	}
}

func TestAnOfferThatNamesNoModelLeavesTheRoleUnbound(t *testing.T) {
	site := inference.ClassifierSite(testBudget(10))
	driver := fake.New()
	health := newRoleHealth()
	client, statePath := lookupClient(t, fake.Roles{
		Provider: "fake", Model: domain.ClaudeCodeNativeDefaultRouteModelID, Driver: driver,
	}, health, []inference.Site{site})
	result, err := client.Call(context.Background(), site.ID, "project-1", "run-1", siteFields(site))
	if err != nil || !result.Fallback || result.Identity != nil || string(result.Output) != site.FailSafe {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if len(driver.Requests()) != 0 || len(ledgerCalls(t, statePath)) != 0 {
		t.Fatal("a line on the native-default offer reached the driver or the ledger")
	}
	if reason := health.unbound[domain.RoleFindingClassifier]; !strings.Contains(reason, "names the native-default model") {
		t.Fatalf("reported reason = %q, want it to say the line names the native-default model", reason)
	}
}

func TestAnOfferTheLaunchCannotPassLeavesTheRoleUnbound(t *testing.T) {
	site := inference.ClassifierSite(testBudget(10))
	for _, model := range []string{"claude explicit", "--dangerously-skip-permissions", strings.Repeat("m", 257)} {
		driver := fake.New()
		health := newRoleHealth()
		client, statePath := lookupClient(t, fake.Roles{Provider: "fake", Model: model, Driver: driver},
			health, []inference.Site{site})
		result, err := client.Call(context.Background(), site.ID, "project-1", "run-1", siteFields(site))
		if err != nil || !result.Fallback || result.Identity != nil {
			t.Fatalf("model %q: result = %+v, %v", model, result, err)
		}
		if len(driver.Requests()) != 0 || len(ledgerCalls(t, statePath)) != 0 {
			t.Fatalf("model %q reached the driver or the ledger", model)
		}
		if health.unbound[domain.RoleFindingClassifier] == "" {
			t.Fatalf("model %q: the refusal was not reported", model)
		}
	}
}
