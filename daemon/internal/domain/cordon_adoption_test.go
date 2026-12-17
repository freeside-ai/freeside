package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var adoptionEpoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func adoptingCordon(vendors ...domain.AgentVendor) domain.CordonSettings {
	return domain.CordonSettings{
		Projects: "/projects", AgentCLI: "/opt/claude", AgentCLISHA256: strings.Repeat("a", 64),
		CodexCLI: "/opt/codex", CodexCLISHA256: strings.Repeat("b", 64),
		AdoptVendorUpdates: vendors,
	}
}

func TestParseCLIVersionAcceptsOnlyFinalThreePartReleases(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]domain.CLIVersion{
		"2.1.351": {Major: 2, Minor: 1, Patch: 351},
		"0.0.0":   {},
	} {
		if got, err := domain.ParseCLIVersion(text); err != nil || got != want || got.String() != text {
			t.Errorf("ParseCLIVersion(%q) = %v, %v; want %v", text, got, err, want)
		}
	}
	for _, text := range []string{"", "2.1", "2.1.3.4", "2.1.3-beta.1", "2.1.3+build", "02.1.3", "v2.1.3", "2.1.3\n", "2.1.9999999999"} {
		if got, err := domain.ParseCLIVersion(text); err == nil {
			t.Errorf("ParseCLIVersion(%q) = %v, want an error", text, got)
		}
	}
	if (domain.CLIVersion{Minor: 10}).Compare(domain.CLIVersion{Minor: 9, Patch: 99}) <= 0 {
		t.Error("0.10.0 doesn't compare above 0.9.99")
	}
}

func TestCordonAdoptionPolicyNeedsAConfiguredCLI(t *testing.T) {
	t.Parallel()
	if err := adoptingCordon(domain.AgentVendorClaude, domain.AgentVendorCodex).Validate(); err != nil {
		t.Fatalf("both configured vendors: %v", err)
	}
	noCodex := adoptingCordon(domain.AgentVendorCodex)
	noCodex.CodexCLI, noCodex.CodexCLISHA256 = "", ""
	for name, settings := range map[string]domain.CordonSettings{
		"unconfigured codex": noCodex,
		"antigravity":        adoptingCordon(domain.AgentVendorAntigravity),
		"unknown vendor":     adoptingCordon("acme"),
		"repeated vendor":    adoptingCordon(domain.AgentVendorClaude, domain.AgentVendorClaude),
	} {
		if err := settings.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestResolveCordonAdoptionPolicyKeepsTheOwnersGrant(t *testing.T) {
	t.Parallel()
	var revisions []domain.InstanceSettingsRevision
	add := func(setBy string, input domain.InstanceSettingsInput) {
		t.Helper()
		input.SetBy = setBy
		revision, err := domain.NewInstanceSettingsRevision(input, len(revisions)+1, adoptionEpoch)
		if err != nil {
			t.Fatal(err)
		}
		revisions = append(revisions, revision)
	}
	cordon := func(settings domain.CordonSettings) domain.InstanceSettingsInput {
		value, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		return domain.InstanceSettingsInput{Section: domain.InstanceSectionCordon, Value: value}
	}
	resolve := func(adopted ...int) (domain.CordonAdoptionPolicy, bool) {
		t.Helper()
		worker := map[int]bool{}
		for _, revision := range adopted {
			worker[revision] = true
		}
		policy, found, err := domain.ResolveCordonAdoptionPolicy(revisions, worker)
		if err != nil {
			t.Fatal(err)
		}
		return policy, found
	}

	add("owner", cordon(adoptingCordon()))
	if policy, found := resolve(); !found || policy.Allows(domain.AgentVendorClaude) {
		t.Errorf("settings with no policy = %+v, %v; want a grant of nothing", policy, found)
	}
	add("owner", cordon(adoptingCordon(domain.AgentVendorClaude)))
	add("daemon", cordon(adoptingCordon(domain.AgentVendorClaude).WithPin(domain.AgentVendorClaude,
		domain.CordonPin{Path: "/opt/claude-2", SHA256: strings.Repeat("c", 64)})))
	policy, found := resolve(3)
	if !found || policy.Revision != 2 || policy.SetBy != "owner" || policy.SettingsRevision != 3 ||
		policy.Settings.AgentCLI != "/opt/claude-2" ||
		!policy.Allows(domain.AgentVendorClaude) || policy.Allows(domain.AgentVendorCodex) {
		t.Errorf("after the worker's own revision = %+v, want the owner's grant at 2 on the pins at 3", policy)
	}
	add("owner", cordon(adoptingCordon()))
	if policy, _ := resolve(3); policy.Revision != 4 || policy.Allows(domain.AgentVendorClaude) {
		t.Errorf("after the owner disabled it = %+v, want no grant", policy)
	}
	add("owner", domain.InstanceSettingsInput{Section: domain.InstanceSectionCordon})
	if policy, found := resolve(3); found {
		t.Errorf("after the cordon was cleared = %+v, want none", policy)
	}
}

func TestCordonAdoptionMovesOnlyForward(t *testing.T) {
	t.Parallel()
	started, err := domain.NewCordonAdoption(domain.CordonAdoptionCandidate{
		Vendor: domain.AgentVendorClaude, Prior: domain.CordonPin{Path: "/opt/claude", SHA256: strings.Repeat("a", 64)},
		ProposedPath: "/opt/claude-2", ProposedSHA256: strings.Repeat("c", 64),
		PolicyRevision: 1, SourceRevision: 1, DaemonBuild: domain.Digest("sha256:" + strings.Repeat("d", 64)),
	}, adoptionEpoch)
	if err != nil {
		t.Fatal(err)
	}
	for _, from := range domain.AllCordonAdoptionStates {
		for _, to := range []domain.CordonAdoptionState{domain.CordonAdoptionCommitted, domain.CordonAdoptionServing} {
			at := started
			at.State = from
			_, err := at.Move(to, "", "", adoptionEpoch)
			allowed := from == domain.CordonAdoptionDraining && to == domain.CordonAdoptionCommitted ||
				from == domain.CordonAdoptionCommitted && to == domain.CordonAdoptionServing
			if allowed != (err == nil) || err != nil && !errors.Is(err, domain.ErrCordonAdoptionTransition) {
				t.Errorf("%s to %s = %v, want allowed %v", from, to, err, allowed)
			}
		}
	}
	draining, err := started.Move(domain.CordonAdoptionDraining, "", "", adoptionEpoch)
	if err != nil {
		t.Fatal(err)
	}
	if err := draining.Validate(); err == nil {
		t.Error("a draining adoption with no versions or proof validated")
	}
	failed, err := started.Move(domain.CordonAdoptionDeferred, domain.CordonAdoptionConformanceFailed, "", adoptionEpoch)
	if err != nil {
		t.Fatal(err)
	}
	again, err := failed.Retry(failed.CordonAdoptionCandidate, adoptionEpoch)
	if err != nil || again.Tries != 2 || again.ProofFailures != 1 || again.State != domain.CordonAdoptionProving {
		t.Errorf("retry = %+v, %v; want the second try with its failure counted", again, err)
	}
}
