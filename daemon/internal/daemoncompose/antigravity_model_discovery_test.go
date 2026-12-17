package daemoncompose

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func seedAntigravityEnrollment(
	t *testing.T, st *store.Store, identity domain.AuthIdentityID, enrollment domain.ClientEnrollmentID, at time.Time,
	kinds ...domain.AntigravityCallKind,
) cordon.AntigravityHome {
	t.Helper()
	ctx := t.Context()
	account := "acct-" + string(identity)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: identity, Provider: domain.AuthProviderGoogle, AccountBinding: account,
			UsagePool: "pool-" + string(identity), AuthStoreMutationLease: true, Enabled: true,
		}, at); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, domain.ClientEnrollment{
			ID: enrollment, AuthIdentityID: identity, HarnessClient: domain.HarnessClientAntigravityCLI,
			Route: "google_antigravity", AuthMethod: domain.AuthMethodCLIHeld,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true, AccountBinding: account,
		}, at)
	}); err != nil {
		t.Fatal(err)
	}
	home := cordon.NewAntigravityHome()
	storetest.SignInAntigravity(t, st, enrollment, domain.DaemonHostID, home.Locator(), at, kinds...)
	return home
}

func antigravityDiscoveredReport(ids ...string) ward.ModelReport {
	report := ward.ModelReport{CLIBuild: "agy 1.24.3"}
	for _, id := range ids {
		efforts := []string{}
		if effort, ok := domain.AntigravityModelEffort(id); ok {
			efforts = []string{effort}
		}
		report.Models = append(report.Models, domain.DiscoveredModel{ID: id, DisplayName: id, EffortLevels: efforts})
	}
	return report
}

func TestModelCatalogRefreshDiscoversAntigravityEnrollmentsForAnAntigravityReviewerAndKeepsTheLastOnFailure(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	seedUsageEnrollment(t, st, "auth-claude", "enroll-claude", "pool-claude", domain.HarnessClientClaudeCode, at)
	seedAntigravityEnrollment(t, st, "auth-agy", "enroll-agy", at)
	token, err := runnerio.NewSetupToken([]byte(authAddTestToken))
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	answer := func() (ward.ModelReport, error) { return antigravityDiscoveredReport("gemini-4-neon-high"), nil }
	var logs bytes.Buffer
	observedAt := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	refresh := modelCatalogRefresh{
		store: st,
		readHostToken: func(_ context.Context, id domain.ClientEnrollmentID, _ int) (runnerio.SetupToken, error) {
			order = append(order, string(id))
			return token, nil
		},
		discoverClaude: func(context.Context, runnerio.SetupToken) (ward.ModelReport, error) {
			return discoveredReport("opus"), nil
		},
		discoverAntigravity: func(
			_ context.Context, enrollment domain.ClientEnrollmentID, identity domain.AuthIdentityID,
		) (runnerio.ModelReport, error) {
			order = append(order, string(enrollment))
			if enrollment != "enroll-agy" || identity != "auth-agy" {
				t.Errorf("Antigravity discovery ran on %s for %s, want enroll-agy for auth-agy", enrollment, identity)
			}
			return answer()
		},
		now: func() time.Time { return observedAt }, logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	refresh.run(t.Context())
	if !slices.Equal(order, []string{"enroll-claude", "enroll-agy"}) {
		t.Fatalf("discovery order = %v, want Claude then Antigravity", order)
	}
	catalog, err := readModelCatalog(t, st, "enroll-agy")
	if err != nil {
		t.Fatal(err)
	}
	if catalog.HarnessBuild != "agy 1.24.3" || !catalog.ObservedAt.Equal(observedAt) || len(catalog.Models) != 1 ||
		!slices.Equal(catalog.Models[0].EffortLevels, []string{"high"}) {
		t.Fatalf("catalog = %+v", catalog)
	}

	for name, tc := range map[string]struct {
		err  error
		logs []string
	}{
		"no approval": {
			fmt.Errorf("the model list: %w", domain.ErrAntigravityCallNotApproved),
			[]string{"level=INFO", "model discovery skipped; the last catalog stands"},
		},
		"signed out": {
			fmt.Errorf("%w; sign in again with `freesided auth re-enroll`", cordon.ErrAntigravitySignedOut),
			[]string{"level=WARN", "model discovery failed; the last catalog stands", "freesided auth re-enroll"},
		},
		"no Google model": {domain.ErrNoDiscoveredModels, []string{"level=WARN", "model discovery failed"}},
	} {
		logs.Reset()
		answer = func() (ward.ModelReport, error) { return ward.ModelReport{}, tc.err }
		refresh.now = func() time.Time { return observedAt.Add(time.Hour) }
		refresh.run(t.Context())
		kept, err := readModelCatalog(t, st, "enroll-agy")
		if err != nil || !kept.ObservedAt.Equal(observedAt) || len(kept.Models) != 1 {
			t.Fatalf("%s: catalog = %+v, err = %v; want the last one kept", name, kept, err)
		}
		for _, line := range tc.logs {
			if !strings.Contains(logs.String(), line) {
				t.Errorf("%s: logs = %s, want %q", name, logs.String(), line)
			}
		}
	}
}

func TestModelCatalogRefreshDiscoversAntigravityOnlyForAnUnattendedCLIHeldReviewer(t *testing.T) {
	t.Parallel()
	reviewer := ClaudeDriverConfig{OperatingMode: domain.ModeUnattended, ReviewAuthMode: runnerio.CodexAuthCLIHeld}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	if newModelCatalogRefresh(st, reviewer, "container", "", nil, nil, nil, nil, slog.New(slog.DiscardHandler)).discoverAntigravity == nil {
		t.Fatal("an Antigravity reviewer's refresh has no Antigravity discoverer")
	}
	subscription := reviewer
	subscription.ReviewAuthMode = runnerio.CodexAuthSubscription
	attended := reviewer
	attended.OperatingMode = domain.ModeAttendedDev
	for name, cfg := range map[string]ClaudeDriverConfig{
		"subscription reviewer": subscription, "attended": attended,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			seedAntigravityEnrollment(t, st, "auth-agy", "enroll-agy", time.Now().UTC().Add(-time.Hour))
			var logs bytes.Buffer
			refresh := newModelCatalogRefresh(st, cfg, "container", "", nil, nil, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
			if refresh.discoverAntigravity != nil {
				t.Error("Antigravity discovery would run")
			}
			refresh.run(t.Context())
			if strings.Count(logs.String(), "Antigravity model discovery skipped") != 1 {
				t.Fatalf("logs = %s", logs.String())
			}
		})
	}
}
