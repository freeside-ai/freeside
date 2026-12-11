package main

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
