package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func discoveredReport(ids ...string) ward.ModelReport {
	report := ward.ModelReport{CLIBuild: "2.1.282 (Claude Code)"}
	for _, id := range ids {
		report.Models = append(report.Models, domain.DiscoveredModel{ID: id, DisplayName: id, EffortLevels: []string{}})
	}
	return report
}

func TestDiscoverAfterEnrollment(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	if err := runAuthAddCommand(context.Background(), claudeAuthAddArgs(t, dbPath, unavailableClaudeCLI),
		strings.NewReader(authAddTestToken+"\n"), io.Discard, io.Discard, authAddTestDeps()); err == nil {
		t.Fatal("auth add enrolled through an unavailable provider")
	}
	if listed := runAuthListForTest(t, dbPath); listed.Identities[0].Enrollments[0].ModelCatalog != nil {
		t.Fatalf("an undiscovered enrollment lists a catalog: %+v", listed.Identities[0].Enrollments[0].ModelCatalog)
	}
	token, err := runnerio.NewSetupToken([]byte(authAddTestToken))
	if err != nil {
		t.Fatal(err)
	}
	const enrollment = domain.ClientEnrollmentID("claude-main/claude_code")

	st := storetest.Open(t, dbPath, store.Options{})
	var stderr bytes.Buffer
	discoverAfterEnrollment(t.Context(), st, func(context.Context, runnerio.SetupToken) (ward.ModelReport, error) {
		return ward.ModelReport{}, errors.New("probe failed")
	}, token, enrollment, &stderr)
	if !strings.Contains(stderr.String(), "warning: model discovery for "+string(enrollment)) {
		t.Fatalf("stderr = %q", stderr.String())
	}
	discoverAfterEnrollment(t.Context(), st, func(context.Context, runnerio.SetupToken) (ward.ModelReport, error) {
		return discoveredReport("opus"), nil
	}, token, enrollment, &stderr)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	listed := runAuthListForTest(t, dbPath)
	catalog := listed.Identities[0].Enrollments[0].ModelCatalog
	if catalog == nil || catalog.HarnessBuild != "2.1.282 (Claude Code)" || len(catalog.Models) != 1 ||
		catalog.Models[0].ID != "opus" {
		t.Fatalf("listed catalog = %+v", catalog)
	}
}
