package daemoncompose

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const codexModelDiscoveryTestImage = "example.test/agent-codex@sha256:" +
	"2222222222222222222222222222222222222222222222222222222222222222"

func codexDiscoveredReport(ids ...string) ward.ModelReport {
	report := ward.ModelReport{CLIBuild: "codex-cli 0.162.1"}
	for _, id := range ids {
		report.Models = append(report.Models,
			domain.DiscoveredModel{ID: id, DisplayName: id, EffortLevels: []string{"low", "max"}})
	}
	return report
}

func TestModelCatalogRefreshDiscoversCodexEnrollmentsForACodexReviewer(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	seedUsageEnrollment(t, st, "auth-claude", "enroll-claude", "pool-claude", domain.HarnessClientClaudeCode, at)
	seedUsageEnrollment(t, st, "auth-codex", "enroll-codex", "pool-codex", domain.HarnessClientCodexCLI, at)
	token, err := runnerio.NewSetupToken([]byte(authAddTestToken))
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	readErr := error(nil)
	var logs bytes.Buffer
	observedAt := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	refresh := modelCatalogRefresh{
		store: st,
		readToken: func(_ context.Context, id domain.ClientEnrollmentID, _ int) (runnerio.SetupToken, error) {
			order = append(order, string(id))
			return token, nil
		},
		discover: func(context.Context, string, runnerio.SetupToken) (ward.ModelReport, error) {
			return discoveredReport("opus"), nil
		},
		image:      modelDiscoveryTestImage,
		codexImage: codexModelDiscoveryTestImage,
		readCodex: func(_ context.Context, id domain.ClientEnrollmentID) (ward.LineupProbeCredential, error) {
			order = append(order, string(id))
			return ward.LineupProbeCredential{}, readErr
		},
		discoverCodex: func(_ context.Context, image string, _ ward.LineupProbeCredential) (ward.ModelReport, error) {
			if image != codexModelDiscoveryTestImage {
				t.Errorf("Codex discovery ran in %q, want the review image", image)
			}
			return codexDiscoveredReport("gpt-6.1-sol", "gpt-6-astra"), nil
		},
		now: func() time.Time { return observedAt }, logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	refresh.run(t.Context())
	if !slices.Equal(order, []string{"enroll-claude", "enroll-codex"}) {
		t.Fatalf("read order = %v, want Claude then Codex", order)
	}
	catalog, err := readModelCatalog(t, st, "enroll-codex")
	if err != nil {
		t.Fatal(err)
	}
	if catalog.HarnessBuild != "codex-cli 0.162.1" || !catalog.ObservedAt.Equal(observedAt) || len(catalog.Models) != 2 {
		t.Fatalf("catalog = %+v", catalog)
	}

	readErr = credential.ErrCredentialReadMutationLeaseLive
	refresh.now = func() time.Time { return observedAt.Add(time.Hour) }
	refresh.run(t.Context())
	kept, err := readModelCatalog(t, st, "enroll-codex")
	if err != nil || !kept.ObservedAt.Equal(observedAt) {
		t.Fatalf("after a refused read: catalog = %+v, err = %v; want the last one kept", kept, err)
	}
	if !strings.Contains(logs.String(), "model discovery failed") || !strings.Contains(logs.String(), "mutation lease is live") {
		t.Fatalf("logs = %s", logs.String())
	}
}

func TestModelCatalogRefreshSkipsCodexEnrollmentsNotOnOAuth(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	seedUsageEnrollment(t, st, "auth-codex", "enroll-codex", "pool-codex", domain.HarnessClientCodexCLI, at)
	seedUsageEnrollmentWithMethod(t, st, "auth-codex-token", "enroll-codex-token", "pool-codex-token",
		domain.HarnessClientCodexCLI, domain.AuthMethodSetupToken, at)
	var read []string
	discovered := 0
	refresh := modelCatalogRefresh{
		store: st,
		readToken: func(_ context.Context, id domain.ClientEnrollmentID, _ int) (runnerio.SetupToken, error) {
			t.Errorf("read setup token for %s; no enrollment is a Claude target", id)
			return runnerio.SetupToken{}, errors.New("unexpected setup-token read")
		},
		discover: func(context.Context, string, runnerio.SetupToken) (ward.ModelReport, error) {
			t.Error("Claude discovery ran; no enrollment is a Claude target")
			return ward.ModelReport{}, errors.New("unexpected Claude discovery")
		},
		image:      modelDiscoveryTestImage,
		codexImage: codexModelDiscoveryTestImage,
		readCodex: func(_ context.Context, id domain.ClientEnrollmentID) (ward.LineupProbeCredential, error) {
			read = append(read, string(id))
			return ward.LineupProbeCredential{}, nil
		},
		discoverCodex: func(context.Context, string, ward.LineupProbeCredential) (ward.ModelReport, error) {
			discovered++
			return codexDiscoveredReport("gpt-6.1-sol"), nil
		},
		now: time.Now, logger: slog.New(slog.DiscardHandler),
	}
	refresh.run(t.Context())
	if !slices.Equal(read, []string{"enroll-codex"}) || discovered != 1 {
		t.Fatalf("Codex credential reads = %v with %d discoveries, want only enroll-codex, once", read, discovered)
	}
	if _, err := readModelCatalog(t, st, "enroll-codex"); err != nil {
		t.Fatalf("OAuth enrollment catalog: %v", err)
	}
	if catalog, err := readModelCatalog(t, st, "enroll-codex-token"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("setup-token enrollment catalog = %+v, %v; want none", catalog, err)
	}
}

func TestModelCatalogRefreshSkipsCodexWithoutACodexReviewer(t *testing.T) {
	t.Parallel()
	codexReviewer := ClaudeDriverConfig{
		OperatingMode: domain.ModeUnattended, ReviewImage: codexModelDiscoveryTestImage,
		ReviewInputRoot: "/private/review", ReviewAuthMode: runnerio.CodexAuthSubscription,
	}
	claudeReviewer := codexReviewer
	claudeReviewer.ReviewAuthMode = runnerio.CodexAuthSetupToken
	apiKeyReviewer := codexReviewer
	apiKeyReviewer.ReviewAuthMode = runnerio.CodexAuthAPIKey
	attended := codexReviewer
	attended.OperatingMode = domain.ModeAttendedDev
	if !codexReviewerConfigured(codexReviewer) {
		t.Fatal("a Codex reviewer is not recognised")
	}
	for name, cfg := range map[string]ClaudeDriverConfig{
		"Claude reviewer": claudeReviewer, "API-key Codex reviewer": apiKeyReviewer, "attended": attended,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if codexReviewerConfigured(cfg) {
				t.Fatal("Codex discovery would run")
			}
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			seedUsageEnrollment(t, st, "auth-codex", "enroll-codex", "pool-codex", domain.HarnessClientCodexCLI,
				time.Now().UTC().Add(-time.Hour))
			var logs bytes.Buffer
			refresh := newModelCatalogRefresh(st, cfg, "container", "", nil, nil,
				func(context.Context, string, ward.LineupProbeCredential) (ward.ModelReport, error) {
					t.Error("Codex discovery ran")
					return ward.ModelReport{}, nil
				}, slog.New(slog.NewTextHandler(&logs, nil)))
			refresh.run(t.Context())
			if strings.Count(logs.String(), "Codex model discovery skipped") != 1 {
				t.Fatalf("logs = %s", logs.String())
			}
		})
	}
}
