package main

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestProjectModesGolden(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	sections := func(repo string, id int, extra map[domain.ProjectSettingsSection]string) map[domain.ProjectSettingsSection]string {
		out := map[domain.ProjectSettingsSection]string{
			domain.ProjectSectionRepository:     `{"repo":"` + repo + `","repository_id":` + strconv.Itoa(id) + `,"base_ref":"main"}`,
			domain.ProjectSectionAllowedPaths:   `["src/**"]`,
			domain.ProjectSectionApprovedRecipe: `"` + string(imagesDigest("a")) + `"`,
			domain.ProjectSectionAgentImage:     `"ghcr.io/owner/agent@sha256:` + strings.Repeat("2", 64) + `"`,
		}
		for section, value := range extra {
			out[section] = value
		}
		return out
	}
	projects := map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"alpha": sections("owner/alpha", 41, nil),
		"beta":  sections("owner/beta", 42, nil),
		"gamma": sections("owner/gamma", 43, map[domain.ProjectSettingsSection]string{
			domain.ProjectSectionExecutionMode: `"ward"`,
		}),
	}
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, id := range []domain.ProjectID{"alpha", "beta", "gamma"} {
			for _, section := range domain.AllProjectSettingsSections {
				value, ok := projects[id][section]
				if !ok {
					continue
				}
				if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
					ProjectID: id, Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
				}, at); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordProjectCordonedMode(ctx, domain.ProjectCordonedMode{ProjectID: "alpha", MovedAt: &at}); err != nil {
			return err
		}
		if err := tx.RecordProjectCordonedMode(ctx, domain.ProjectCordonedMode{
			ProjectID: "gamma", WaitingOn: "the remediator's cordoned launch: no record",
		}); err != nil {
			return err
		}
		return tx.RecordProjectCordonedMode(ctx, domain.ProjectCordonedMode{
			ProjectID: "beta",
			WaitingOn: "the recipe's history command \"bash scripts/check-commit-messages.sh\" has no cordoned check yet (#4003)",
		})
	}); err != nil {
		t.Fatal(err)
	}
	recordClaudeProofs(t, st, passingClaudeProofs(daemoncompose.WardAdapterProof,
		daemoncompose.CordonedAdapterProof(domain.StageNameImplementation),
		daemoncompose.CordonedAdapterProof(domain.StageNameSpecification),
		daemoncompose.CordonedAdapterProof(domain.StageNameReview))...)
	modes, err := readProjectModesFrom(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(modes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "project_modes", append(got, '\n'))
}

type claudeProofResult struct {
	proof    daemoncompose.AdapterProof
	observed domain.LaunchCapabilitySet
	runErr   error
}

func passingClaudeProofs(proofs ...daemoncompose.AdapterProof) []claudeProofResult {
	results := make([]claudeProofResult, 0, len(proofs))
	for _, proof := range proofs {
		results = append(results, claudeProofResult{proof: proof, observed: testObservedClaudeCapabilities()})
	}
	return results
}

func recordClaudeProofs(t *testing.T, st *store.Store, results ...claudeProofResult) {
	t.Helper()
	for _, result := range results {
		if err := daemoncompose.RecordObservedAdapterConformance(t.Context(), st, result.proof,
			result.observed, result.runErr, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProjectModesListOnlyTheHeldClaudeLaunchesOfAClassInUse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for section, value := range map[domain.ProjectSettingsSection]string{
			domain.ProjectSectionRepository:     `{"repo":"owner/alpha","repository_id":41,"base_ref":"main"}`,
			domain.ProjectSectionAllowedPaths:   `["src/**"]`,
			domain.ProjectSectionApprovedRecipe: `"` + string(imagesDigest("a")) + `"`,
			domain.ProjectSectionAgentImage:     `"ghcr.io/owner/agent@sha256:` + strings.Repeat("2", 64) + `"`,
		} {
			if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
				ProjectID: "alpha", Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
			}, time.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	review := daemoncompose.CordonedAdapterProof(domain.StageNameReview)
	reviewCapabilities := domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
		domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance)
	recordClaudeProofs(t, st, passingClaudeProofs(
		daemoncompose.CordonedAdapterProof(domain.StageNameImplementation),
		daemoncompose.CordonedAdapterProof(domain.StageNameSpecification))...)
	held := func(t *testing.T) []heldLaunch {
		t.Helper()
		modes, err := readProjectModesFrom(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		return modes.HeldLaunches
	}

	recordClaudeProofs(t, st, claudeProofResult{proof: review, observed: reviewCapabilities})
	beforeMove := held(t)
	if len(beforeMove) != 2 || !slices.ContainsFunc(beforeMove, func(hold heldLaunch) bool {
		return hold.Launch == domain.StageNameSpecification && hold.ClassWide &&
			hold.RunnerClass == domain.BackendFreshVMReadOnlyVolumeHandoff
	}) {
		t.Fatalf("before the move: held launches = %+v, want the Ward class-wide launches its specifier still runs on", beforeMove)
	}
	movedAt := time.Now().UTC()
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordProjectCordonedMode(ctx, domain.ProjectCordonedMode{ProjectID: "alpha", MovedAt: &movedAt})
	}); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		name   string
		record claudeProofResult
		want   string
	}{
		{name: "failed", record: claudeProofResult{proof: review, runErr: errors.New("the proof's run ended")}, want: "outcome"},
		{name: "short of severance", record: claudeProofResult{proof: review, observed: domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools,
			domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput)}, want: "context_severance"},
		{name: "passed without mutation", record: claudeProofResult{proof: review, observed: reviewCapabilities}},
	} {
		recordClaudeProofs(t, st, step.record)
		got := held(t)
		if step.want == "" {
			if got != nil {
				t.Fatalf("%s review: held launches = %+v, want none", step.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Launch != domain.StageNameReview || got[0].Vendor != domain.AgentVendorClaude ||
			got[0].RunnerClass != domain.BackendCordonedHostProcess || got[0].ClassWide ||
			!strings.Contains(got[0].Reason, step.want) {
			t.Fatalf("%s review: held launches = %+v, want only the cordoned Claude review naming %q", step.name, got, step.want)
		}
	}
}
