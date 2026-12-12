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

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const antigravityModelDiscoveryTestImage = "registry.example/agent-agy@sha256:" +
	"3333333333333333333333333333333333333333333333333333333333333333"

func seedAntigravityEnrollment(
	t *testing.T, st *store.Store, identity domain.AuthIdentityID, enrollment domain.ClientEnrollmentID, at time.Time,
) {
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
		if err := tx.RecordClientEnrollment(ctx, domain.ClientEnrollment{
			ID: enrollment, AuthIdentityID: identity, HarnessClient: domain.HarnessClientAntigravityCLI,
			Route: "google_antigravity", AuthMethod: domain.AuthMethodCLIHeld,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true, AccountBinding: account,
		}, at); err != nil {
			return err
		}
		binding := &domain.LeaseGenerationBinding{EnrollmentID: enrollment, AuthStoreVolume: "home-" + string(enrollment)}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, identity, "seed", binding, at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		if _, err := tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment, AuthStoreVolume: binding.AuthStoreVolume,
			LeaseFence: lease.Fence, AccountBinding: account, RecordedAt: at,
		}, at); err != nil {
			return err
		}
		return tx.ReleaseAuthStoreMutationLease(ctx, identity, "seed", lease.Fence, at)
	}); err != nil {
		t.Fatal(err)
	}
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
		readToken: func(_ context.Context, id domain.ClientEnrollmentID, _ int) (runnerio.SetupToken, error) {
			order = append(order, string(id))
			return token, nil
		},
		discover: func(context.Context, string, runnerio.SetupToken) (ward.ModelReport, error) {
			return discoveredReport("opus"), nil
		},
		image:            modelDiscoveryTestImage,
		antigravityImage: antigravityModelDiscoveryTestImage,
		discoverAntigravity: func(
			_ context.Context, image string, home ward.ReviewHome, identity domain.AuthIdentityID,
		) (ward.ModelReport, error) {
			order = append(order, string(home.EnrollmentID))
			want := ward.ReviewHome{EnrollmentID: "enroll-agy", Generation: 1, Volume: "home-enroll-agy"}
			if image != antigravityModelDiscoveryTestImage || home != want || identity != "auth-agy" {
				t.Errorf("Antigravity discovery ran in %q on %+v for %q, want the review image on %+v for auth-agy",
					image, home, identity, want)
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
			fmt.Errorf("%w: %w", ward.ErrAntigravityModelListNotApproved, domain.ErrAntigravityCallNotApproved),
			[]string{"level=INFO", "model discovery skipped; the last catalog stands"},
		},
		"signed out": {
			fmt.Errorf("%w; sign in again with `freesided auth re-enroll`", ward.ErrAntigravitySignedOut),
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
	reviewer := ClaudeDriverConfig{
		OperatingMode: domain.ModeUnattended, ReviewImage: antigravityModelDiscoveryTestImage,
		ReviewAuthMode: runnerio.CodexAuthCLIHeld,
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	configured := newModelCatalogRefresh(st, reviewer, "container", "", nil, nil, nil, slog.New(slog.DiscardHandler))
	if configured.antigravityImage != reviewer.ReviewImage || configured.discoverAntigravity == nil {
		t.Fatalf("an Antigravity reviewer's refresh = image %q, discoverer set %t; want the review image and a discoverer",
			configured.antigravityImage, configured.discoverAntigravity != nil)
	}
	subscription := reviewer
	subscription.ReviewAuthMode = runnerio.CodexAuthSubscription
	attended := reviewer
	attended.OperatingMode = domain.ModeAttendedDev
	noImage := reviewer
	noImage.ReviewImage = ""
	for name, cfg := range map[string]ClaudeDriverConfig{
		"subscription reviewer": subscription, "attended": attended, "no review image": noImage,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			seedAntigravityEnrollment(t, st, "auth-agy", "enroll-agy", time.Now().UTC().Add(-time.Hour))
			var logs bytes.Buffer
			refresh := newModelCatalogRefresh(st, cfg, "container", "", nil, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
			refresh.discoverAntigravity = func(context.Context, string, ward.ReviewHome, domain.AuthIdentityID) (ward.ModelReport, error) {
				t.Error("Antigravity discovery ran")
				return ward.ModelReport{}, nil
			}
			refresh.run(t.Context())
			if strings.Count(logs.String(), "Antigravity model discovery skipped") != 1 {
				t.Fatalf("logs = %s", logs.String())
			}
		})
	}
}
