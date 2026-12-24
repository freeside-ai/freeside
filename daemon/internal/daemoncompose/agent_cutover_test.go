package daemoncompose

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestWriterRoleItemSaysWhatClosesIt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	failure := &RoleAdmissionError{Role: domain.RoleSpecifier, Err: errors.New("adapter proof ran 3m0s")}
	for name, file := range map[string]func(context.Context, *store.Store) error{
		"at activation": func(ctx context.Context, st *store.Store) error {
			return ActivateAgentSelection(ctx, st, failure, now)
		},
		"before the engine": func(ctx context.Context, st *store.Store) error {
			return ReportRoleFailure(ctx, st, failure, now)
		},
	} {
		ctx := t.Context()
		st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
		if err := file(ctx, st); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
			if err != nil {
				return err
			}
			if len(items) != 1 || !isWriterRoleItem(items[0].ID) ||
				!strings.Contains(items[0].Reason, "closes on the next start whose writer-role check passes") ||
				!strings.Contains(items[0].Reason, "reruns the adapter conformance proof") {
				t.Errorf("%s: items %+v", name, items)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

type testAdmissionRefusal struct{ *engine.AgentAdmissionRefusal }

func (r testAdmissionRefusal) Error() string {
	return "role implementer: refused at " + string(r.Refusal.Check)
}

func (r testAdmissionRefusal) Unwrap() error { return r.AgentAdmissionRefusal }

func TestAgentSelectionGateRechecksALaunchCoverageHold(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	refusal := func(check domain.AdmissionCheck) *RoleAdmissionError {
		return &RoleAdmissionError{Role: domain.RoleImplementer, Err: testAdmissionRefusal{
			&engine.AgentAdmissionRefusal{Refusal: domain.AdmissionRefusal{Check: check}},
		}}
	}
	for name, tc := range map[string]struct {
		failure   *RoleAdmissionError
		check     *RoleAdmissionError
		wantCheck bool
		wantOpen  bool
	}{
		"a coverage hold whose check passes lifts": {
			failure: refusal(domain.AdmissionCheckAgentLaunchCoverage), wantCheck: true, wantOpen: true,
		},
		"another check's hold is not rechecked": {
			failure: refusal(domain.AdmissionCheckAgentPrompt),
		},
		"a coverage hold whose check still fails holds": {
			failure: refusal(domain.AdmissionCheckAgentLaunchCoverage),
			check:   refusal(domain.AdmissionCheckAgentLaunchCoverage), wantCheck: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			retired := retiredCausePrefix + "identity"
			if err := convergeHealthItems(ctx, st, agentSelectionItemKind, agentSelectionCauses(map[string]string{
				retired: "a retired identity owns open work",
			}), nil, now); err != nil {
				t.Fatal(err)
			}
			if err := ReportRoleFailure(ctx, st, tc.failure, now); err != nil {
				t.Fatal(err)
			}
			gate := newAgentSelectionGate(st, tc.failure)
			checked := false
			if err := gate.recheck(ctx, func(context.Context) *RoleAdmissionError {
				checked = true
				return tc.check
			}, now); err != nil {
				t.Fatal(err)
			}
			if checked != tc.wantCheck {
				t.Fatalf("check ran %t, want %t", checked, tc.wantCheck)
			}
			if err := gate.admit(ctx); (err == nil) != tc.wantOpen {
				t.Fatalf("gate after recheck = %v, want open %t", err, tc.wantOpen)
			}
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
				if err != nil {
					return err
				}
				var role, retiredOpen bool
				for _, item := range items {
					role = role || isWriterRoleItem(item.ID)
					retiredOpen = retiredOpen || strings.HasPrefix(string(item.ID), AgentSelectionItemPrefix+retired)
				}
				if role == tc.wantOpen || !retiredOpen {
					t.Errorf("role item open %t and retired item open %t, want %t and true", role, retiredOpen, !tc.wantOpen)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("a store that refuses the item write holds", func(t *testing.T) {
		t.Parallel()
		st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
		failure := refusal(domain.AdmissionCheckAgentLaunchCoverage)
		gate := newAgentSelectionGate(st, failure)
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gate.recheck(t.Context(), func(context.Context) *RoleAdmissionError { return nil }, now); err == nil {
			t.Fatal("recheck succeeded on a closed store")
		}
		if gate.current() != failure {
			t.Fatalf("gate holds %v after a refused write, want the start's failure", gate.current())
		}
	})
}

func TestRoutedReviewEndpointsFollowTheVendorAndAuthMode(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		client domain.HarnessClientKind
		mode   runnerio.CodexAuthMode
		want   []string
	}{
		"Claude":             {domain.HarnessClientClaudeCode, runnerio.CodexAuthSetupToken, []string{"api.anthropic.com:443"}},
		"Codex subscription": {domain.HarnessClientCodexCLI, runnerio.CodexAuthSubscription, []string{"chatgpt.com:443"}},
		"Codex API key":      {domain.HarnessClientCodexCLI, runnerio.CodexAuthAPIKey, []string{"api.openai.com:443"}},
	} {
		if got := RoutedReviewEndpoints(mustRoutedReviewProvider(tc.client), tc.mode); !slices.Equal(got, tc.want) {
			t.Errorf("%s endpoints = %q, want %q", name, got, tc.want)
		}
	}
}

func TestRoutedReviewConfigGivesOnlyCodexATokenFloor(t *testing.T) {
	t.Parallel()
	codex := RoutedReviewConfig(mustRoutedReviewProvider(domain.HarnessClientCodexCLI), reviewjournal.ReviewConfiguration{})
	if codex.AccessTokenLifetimeFloor != time.Hour || codex.AccessTokenRefreshThreshold != 2*time.Hour {
		t.Fatalf("Codex config = %+v, want an hour floor and a two-hour refresh threshold", codex)
	}
	claude := RoutedReviewConfig(mustRoutedReviewProvider(domain.HarnessClientClaudeCode), reviewjournal.ReviewConfiguration{})
	if claude.AccessTokenLifetimeFloor != 0 || claude.AccessTokenRefreshThreshold != 0 {
		t.Fatalf("Claude config = %+v, want no floor", claude)
	}
}

func TestHealthItemKindsShareNoPrefix(t *testing.T) {
	t.Parallel()
	kinds := []healthItemKind{agentSelectionItemKind, judgmentRoleItemKind, inferenceLedgerItemKind, stageIntentItemKind}
	for i, a := range kinds {
		for j, b := range kinds {
			if i != j && strings.HasPrefix(a.Prefix, b.Prefix) {
				t.Errorf("kind %s's prefix %q starts with kind %s's %q", a.Code, a.Prefix, b.Code, b.Prefix)
			}
		}
	}
}

func TestAgentSelectionItemsBlockUnattendedAdmission(t *testing.T) {
	t.Parallel()
	for cause, item := range agentSelectionCauses(map[string]string{RoleCausePrefix + "implementer": "inactive"}) {
		if item.Posture != domain.HealthPostureBlocking || item.Impairs != domain.ImpairedCapabilityUnattendedAdmission {
			t.Errorf("cause %s = %+v, want a blocking item impairing unattended admission", cause, item)
		}
	}
}

func TestConvergeHealthItemsKeepsAnOpenItemsFirstReason(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	for _, reason := range []string{"first reason", "second reason"} {
		if err := convergeHealthItems(ctx, st, agentSelectionItemKind, agentSelectionCauses(map[string]string{
			RoleCausePrefix + "implementer": reason,
		}), nil, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		if len(items) != 1 || items[0].Reason != "first reason" {
			t.Errorf("open items %+v, want the one item with the reason it opened with", items)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheWriterRoleCheckReadsOnlyCordonedProofs(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	prompt := domain.Digest("sha256:" + strings.Repeat("1", 64))
	sc := Scenario{}
	agents, err := scenarioAgentSelection(sc, map[string]domain.Digest{
		"specification": prompt, "implementation": prompt, "remediation": prompt,
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	prompts := map[domain.RoleName]domain.Digest{
		domain.RoleSpecifier: prompt, domain.RoleImplementer: prompt, domain.RoleRemediator: prompt,
	}
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	wardProof := []AdapterProof{WardAdapterProof}
	cordonedProofs := []AdapterProof{
		CordonedAdapterProof(domain.StageNameSpecification), CordonedAdapterProof(domain.StageNameImplementation),
	}
	for name, tc := range map[string]struct {
		proofs   []AdapterProof
		wantHold bool
	}{
		"only cordoned proofs":  {proofs: cordonedProofs},
		"only the ward's proof": {proofs: wardProof, wantHold: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				_, err := seedScenarioSubscription(ctx, tx, sc.Subscriptions()[0], 1, now)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, proof := range tc.proofs {
				if err := RecordObservedAdapterConformance(ctx, st, proof, adapter.LaunchCapabilities, nil, now); err != nil {
					t.Fatal(err)
				}
			}
			failure := checkWriterRolesOn(ctx, st, agents, domain.BackendCordonedHostProcess, prompts, now)
			if tc.wantHold != (failure != nil) || failure != nil && !launchCoverageRefusal(failure) {
				t.Fatalf("writer-role check = %v, want a launch-coverage hold %t", failure, tc.wantHold)
			}
		})
	}
}

func isWriterRoleItem(id domain.ItemID) bool {
	return strings.HasPrefix(string(id), AgentSelectionItemPrefix+RoleCausePrefix)
}
