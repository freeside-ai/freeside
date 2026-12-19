package daemoncompose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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

func nativeCodexDiscovery(t *testing.T) (*store.Store, *ClaudeDriverConfig) {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	cfg := seedCodexUsage(t, st, "acct-auth-codex", fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix()))
	cfg.OperatingMode, cfg.ReviewAuthMode = domain.ModeUnattended, runnerio.CodexAuthSubscription
	cfg.ReviewImage = codexModelDiscoveryTestImage
	return st, cfg
}

func TestNativeCodexDiscoveryReadsARenewedStoreWithoutAContainer(t *testing.T) {
	t.Parallel()
	st, cfg := nativeCodexDiscovery(t)
	refresh := newModelCatalogRefresh(st, *cfg, filepath.Join(t.TempDir(), "absent-container"), "", nil, nil,
		func(context.Context, string, ward.LineupProbeCredential) (ward.ModelReport, error) {
			t.Error("a native reviewer's discovery ran the review image")
			return ward.ModelReport{}, errors.New("no container")
		}, nil, slog.New(slog.DiscardHandler))
	if refresh.discoverCodexOnHost == nil || refresh.codexImage != "" || refresh.readCodex != nil {
		t.Fatal("a pinned subscription reviewer still discovers through its image")
	}
	root, err := os.OpenRoot(cfg.ReviewInputRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	body, err := root.ReadFile("auth.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("auth.json", append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	failure := error(nil)
	refresh.logger = slog.New(slog.NewTextHandler(&logs, nil))
	refresh.discoverCodexOnHost = credential.CodexModelCollector{
		Store: st, InputRoot: cfg.ReviewInputRoot,
		List: func(ctx context.Context, snapshot runnerio.CodexAccessSnapshot, account string) (runnerio.ModelReport, error) {
			if account != "acct-auth-codex" || bytes.Contains(snapshot.Reveal(), []byte("synthetic-renewal")) ||
				bytes.Contains(snapshot.Reveal(), []byte("private-owner")) {
				t.Error("discovery received more than the enrolled account's access token")
			}
			now := time.Now().UTC()
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, err := tx.AcquireAuthStoreMutationLease(ctx, "auth-codex", "renewal", now, now.Add(time.Minute))
				return err
			}); !errors.Is(err, store.ErrLeaseHeld) {
				t.Errorf("renewal during discovery = %v, want it refused by the read hold", err)
			}
			return codexDiscoveredReport("gpt-6.1-sol"), failure
		},
	}.Discover
	refresh.run(t.Context())
	first, err := readModelCatalog(t, st, "enroll-codex")
	if err != nil || len(first.Models) != 1 {
		t.Fatalf("catalog after a renewal = %+v, %v; logs %s", first, err, logs.String())
	}
	failure = errors.New("the Codex provider did not return its model list")
	refresh.run(t.Context())
	kept, err := readModelCatalog(t, st, "enroll-codex")
	if err != nil || !kept.ObservedAt.Equal(first.ObservedAt) || !strings.Contains(logs.String(), "the last catalog stands") {
		t.Fatalf("catalog after a failure = %+v, %v; want the first one", kept, err)
	}
	now := time.Now().UTC()
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.AcquireAuthStoreMutationLease(t.Context(), "auth-codex", "renewal", now, now.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal("the discovery hold leaked", err)
	}
	if _, err := refresh.discoverCodexOnHost(t.Context(), "enroll-codex", 1); err == nil || !strings.Contains(err.Error(), "being updated") {
		t.Fatalf("discovery during a renewal = %v, want it refused", err)
	}
}

func TestNativeCodexDiscoveryRefusesAnUnverifiedStore(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*testing.T, *ClaudeDriverConfig) int{
		"superseded generation": func(*testing.T, *ClaudeDriverConfig) int { return 2 },
		"another account": func(t *testing.T, cfg *ClaudeDriverConfig) int {
			root, err := os.OpenRoot(cfg.ReviewInputRoot)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			body, err := root.ReadFile("auth.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile("auth.json", bytes.ReplaceAll(body, []byte("acct-auth-codex"), []byte("acct-other")), 0o600); err != nil {
				t.Fatal(err)
			}
			return 1
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, cfg := nativeCodexDiscovery(t)
			generation := mutate(t, cfg)
			_, err := credential.CodexModelCollector{
				Store: st, InputRoot: cfg.ReviewInputRoot,
				List: func(context.Context, runnerio.CodexAccessSnapshot, string) (runnerio.ModelReport, error) {
					t.Error("released an unverified credential")
					return runnerio.ModelReport{}, nil
				},
			}.Discover(t.Context(), "enroll-codex", generation)
			if err == nil || strings.Contains(err.Error(), "acct-") {
				t.Fatalf("discovery = %v, want a refusal that names no account", err)
			}
		})
	}
}
