package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestReviewCredentialReadsTheAdmittedGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admission := fake.ReviewAdmission(domain.RoleReviewer, "run-1", "review-1")
	admission.AgentBinding.EnrollmentID, admission.AgentBinding.EnrollmentGeneration = "claude-second/claude_code", 3
	token := judgmentTestToken(t, judgmentSecondToken)
	var reads []string
	read := func(_ context.Context, id domain.ClientEnrollmentID, ordinal int) (runnerio.SetupToken, error) {
		reads = append(reads, fmt.Sprintf("%s@%d", id, ordinal))
		return token, nil
	}
	claude := mustRoutedReviewProvider(domain.HarnessClientClaudeCode)

	admitted, err := reviewCredential(claude, read)(ctx, admission)
	if err != nil {
		t.Fatalf("read the admitted generation: %v", err)
	}
	if !slices.Equal(reads, []string{"claude-second/claude_code@3"}) {
		t.Fatalf("reads = %v, want the admitted generation", reads)
	}
	if printed := fmt.Sprintf("%v %+v %#v %s", admitted, admitted, admitted, admitted); strings.Contains(printed, judgmentSecondToken) {
		t.Fatalf("a formatted credential prints the token: %s", printed)
	}

	for cause, want := range map[error]domain.ReviewFailureClass{
		credential.ErrCredentialReadDigestMismatch:    domain.ReviewFailureConfiguration,
		credential.ErrCredentialReadGenerationChanged: domain.ReviewFailureConfiguration,
		credential.ErrCredentialReadUnsupported:       domain.ReviewFailureConfiguration,
		credential.ErrCredentialReadMutationLeaseLive: domain.ReviewFailureTransient,
		credential.ErrCredentialReadHoldEnded:         domain.ReviewFailureTransient,
		errors.New("exporter container exited"):       domain.ReviewFailureTransient,
	} {
		refusing := func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
			return runnerio.SetupToken{}, cause
		}
		_, err := reviewCredential(claude, refusing)(ctx, admission)
		if !errors.Is(err, cause) {
			t.Fatalf("a failed read = %v, want it to wrap %v", err, cause)
		}
		var failure *exec.ReviewSourceFailure
		switch want {
		case domain.ReviewFailureConfiguration:
			if !errors.Is(err, engine.ErrAgentNotAdmissible) || errors.As(err, &failure) {
				t.Errorf("read failing with %v = %v, want a refusal", cause, err)
			}
		default:
			if exec.ClassifyReviewSourceFailure(err) != want || errors.Is(err, engine.ErrAgentNotAdmissible) {
				t.Errorf("read failing with %v = %v, want a %s failure", cause, err, want)
			}
		}
	}

	reads = nil
	codex := mustRoutedReviewProvider(domain.HarnessClientCodexCLI)
	if _, err := reviewCredential(codex, read)(ctx, admission); !errors.Is(err, engine.ErrAgentNotAdmissible) || reads != nil {
		t.Fatalf("a Codex source = %v after reads %v, want a refusal that reads nothing", err, reads)
	}
}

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
			if len(items) != 1 || !IsWriterRoleItem(items[0].ID) ||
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
					role = role || IsWriterRoleItem(item.ID)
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
	codex := RoutedReviewConfig(mustRoutedReviewProvider(domain.HarnessClientCodexCLI), ward.CodexReviewConfig{})
	if codex.AccessTokenLifetimeFloor != time.Hour || codex.AccessTokenRefreshThreshold != 2*time.Hour {
		t.Fatalf("Codex config = %+v, want an hour floor and a two-hour refresh threshold", codex)
	}
	claude := RoutedReviewConfig(mustRoutedReviewProvider(domain.HarnessClientClaudeCode), ward.CodexReviewConfig{})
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

func TestTheWriterRoleCheckReadsTheProofOfTheClassInUse(t *testing.T) {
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
	project := ServedProject{ProjectID: "project-gadgets", RecipeBinding: &domain.RecipeBinding{}}
	wardProof := []AdapterProof{WardAdapterProof}
	cordonedProofs := []AdapterProof{
		CordonedAdapterProof(domain.StageNameSpecification), CordonedAdapterProof(domain.StageNameImplementation),
	}
	for name, tc := range map[string]struct {
		off      bool
		proofs   []AdapterProof
		wantHold bool
	}{
		"ward off with only cordoned proofs":    {off: true, proofs: cordonedProofs},
		"ward off with only the ward's proof":   {off: true, proofs: wardProof, wantHold: true},
		"ward in use with only the ward's":      {proofs: wardProof},
		"ward in use with only cordoned proofs": {proofs: cordonedProofs, wantHold: true},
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
			var moved []domain.ProjectID
			if tc.off {
				moved = append(moved, project.ProjectID)
			}
			use := testWardUse(t, st, movedAuthorities(moved...), project)
			use.decideOff(ctx)
			failure := checkWriterRolesOn(ctx, st, agents, use.writerClass(), prompts, now)
			if tc.wantHold != (failure != nil) || failure != nil && !launchCoverageRefusal(failure) {
				t.Fatalf("writer-role check = %v, want a launch-coverage hold %t", failure, tc.wantHold)
			}
		})
	}
}
