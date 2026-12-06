package domain_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

func TestValidLaunchOptionValueIsTheInferenceLaunchValueRule(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value string
		want  bool
	}{
		"a model id":              {"claude-opus-5-5", true},
		"at the byte bound":       {strings.Repeat("a", 256), true},
		"one byte over the bound": {strings.Repeat("a", 257), false},
		"a leading dash":          {"-m", false},
		"a space":                 {"x high", false},
		"a no-break space":        {"x high", false},
		"a control character":     {"x\x07high", false},
		"invalid utf-8":           {"x\xffhigh", false},
	} {
		if got := domain.ValidLaunchOptionValue(tc.value); got != tc.want {
			t.Errorf("%s: domain.ValidLaunchOptionValue = %t, want %t", name, got, tc.want)
		}
		if got := inference.ValidLaunchValue(tc.value); got != tc.want {
			t.Errorf("%s: inference.ValidLaunchValue = %t, want %t", name, got, tc.want)
		}
	}
}

func agentSelectionRulesCatalogListing(in *domain.AgentSelectionInput, model, effort string) {
	in.Catalog.Models = append(in.Catalog.Models, domain.DiscoveredModel{
		ID: model, DisplayName: "Listed", EffortLevels: []string{effort},
	})
}

func TestResolveAgentSelectionRefusesACatalogListedValueALaunchCannotPass(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*domain.AgentSelectionInput){
		"a listed model with a leading dash": func(in *domain.AgentSelectionInput) {
			agentSelectionRulesCatalogListing(in, "-m", "high")
			in.Names.Model, in.Names.Effort = "-m", "high"
		},
		"a listed effort with a space": func(in *domain.AgentSelectionInput) {
			agentSelectionRulesCatalogListing(in, "gpt-5.6-odd", "x high")
			in.Names.Model, in.Names.Effort = "gpt-5.6-odd", "x high"
		},
	} {
		in := selectionInput(t)
		mutate(&in)
		_, err := domain.ResolveAgentSelection(in)
		if !errors.Is(err, domain.ErrAgentJoinInvalid) {
			t.Errorf("%s: ResolveAgentSelection = %v, want ErrAgentJoinInvalid", name, err)
		}
		if errors.Is(err, domain.ErrDiscoveredModelUnserved) || errors.Is(err, domain.ErrDiscoveredEffortUnserved) {
			t.Errorf("%s: ResolveAgentSelection = %v, refused as unserved, not as a launch value", name, err)
		}
	}
}

func TestResolveAgentSelectionRefusalQuotesNoCatalogString(t *testing.T) {
	t.Parallel()
	catalogStrings := []string{"catalog-only-model", "Catalog Only Name", "catalog-only-effort", "catalog-only-build"}
	for name, mutate := range map[string]func(*domain.AgentSelectionInput){
		"a model the catalog lacks": func(in *domain.AgentSelectionInput) {
			in.Names.Model = "gpt-5.6-luna"
		},
		"an effort the model does not report": func(in *domain.AgentSelectionInput) {
			in.Names.Effort = "max"
		},
	} {
		in := selectionInput(t)
		in.Catalog.HarnessBuild = "catalog-only-build"
		in.Catalog.Models[0].DisplayName = "Catalog Only Name"
		in.Catalog.Models[0].EffortLevels = append(in.Catalog.Models[0].EffortLevels, "catalog-only-effort")
		in.Catalog.Models = append(in.Catalog.Models, domain.DiscoveredModel{
			ID: "catalog-only-model", DisplayName: "Catalog Only Name", EffortLevels: []string{"catalog-only-effort"},
		})
		mutate(&in)
		_, err := domain.ResolveAgentSelection(in)
		if !errors.Is(err, domain.ErrAgentJoinInvalid) {
			t.Fatalf("%s: ResolveAgentSelection = %v, want ErrAgentJoinInvalid", name, err)
		}
		for _, quoted := range catalogStrings {
			if strings.Contains(err.Error(), quoted) {
				t.Errorf("%s: refusal %q quotes the catalog's %q", name, err, quoted)
			}
		}
	}
}

func agentSelectionRulesCallAdapter(t *testing.T, build string, caps ...domain.LaunchCapability) domain.AdapterFragment {
	t.Helper()
	f := adapterFragment(t)
	f.ClientKind, f.Vendor = domain.HarnessClientClaudeCode, domain.AgentVendorClaude
	f.AdapterBuild = build
	f.LaunchCapabilities = domain.NewLaunchCapabilitySet(
		append(caps, domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput)...)
	f.SendableEfforts = []domain.EffortLevel{domain.EffortHigh}
	digest, err := f.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	f.Digest = digest
	return f
}

func TestSelectAdapterForCallRefusesAnAdapterWithEitherToolCapability(t *testing.T) {
	t.Parallel()
	for name, adapter := range map[string]domain.AdapterFragment{
		"read tools only":     agentSelectionRulesCallAdapter(t, "claude_code_read@build-1", domain.LaunchCapReadTools),
		"mutation tools only": agentSelectionRulesCallAdapter(t, "claude_code_write@build-1", domain.LaunchCapMutationTools),
	} {
		if _, err := domain.SelectAdapterForCall(
			[]domain.AdapterFragment{adapter}, domain.HarnessClientClaudeCode, "high",
		); !errors.Is(err, domain.ErrNoAdapterForLaunch) {
			t.Errorf("%s: SelectAdapterForCall = %v, want ErrNoAdapterForLaunch", name, err)
		}
	}
	toolless := agentSelectionRulesCallAdapter(t, "claude_code_call@build-1")
	if got, err := domain.SelectAdapterForCall(
		[]domain.AdapterFragment{toolless}, domain.HarnessClientClaudeCode, "high",
	); err != nil || got.Digest != toolless.Digest {
		t.Fatalf("a toolless adapter: SelectAdapterForCall = %v, %v", got.AdapterBuild, err)
	}
}

func TestSelectionTreatmentDigestRecordsHarnessDefaultWhenTheAdapterSendsNoEffort(t *testing.T) {
	t.Parallel()
	route := routeFragment(t)
	launch := sealedLaunch(t, launchSpec(t))
	for _, tc := range []struct {
		effort, effective string
	}{
		{"harness_default", "harness_default"},
		{"high", "high"},
	} {
		in := selectionInput(t)
		in.Names.Effort = tc.effort
		selection, err := domain.ResolveAgentSelection(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := domain.SelectionTreatmentDigest(route, in.Adapter, launch.Digest, selection)
		if err != nil {
			t.Fatal(err)
		}
		want, err := domain.ComputeTreatmentDigest(
			route, in.Adapter.Digest, launch.Digest, selection.ModelID, tc.effort, tc.effective)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("effort %s: treatment digest %s, want the one with effective effort %s (%s)",
				tc.effort, got, tc.effective, want)
		}
	}
}
