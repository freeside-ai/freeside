package daemoncompose

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func discoveredReport(ids ...string) runnerio.ModelReport {
	report := runnerio.ModelReport{CLIBuild: "2.1.282 (Claude Code)"}
	for _, id := range ids {
		report.Models = append(report.Models, domain.DiscoveredModel{ID: id, DisplayName: id, EffortLevels: []string{}})
	}
	return report
}

func readModelCatalog(t *testing.T, st *store.Store, id domain.ClientEnrollmentID) (domain.DiscoveredModelCatalog, error) {
	t.Helper()
	var catalog domain.DiscoveredModelCatalog
	err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		catalog, err = tx.GetDiscoveredModelCatalog(t.Context(), id)
		return err
	})
	return catalog, err
}

func TestModelCatalogRefreshDiscoversEachEnabledClaudeEnrollment(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	seedUsageEnrollment(t, st, "auth-claude", "enroll-claude", "pool-claude", domain.HarnessClientClaudeCode, at)
	seedUsageEnrollment(t, st, "auth-off", "enroll-off", "pool-off", domain.HarnessClientClaudeCode, at)
	seedUsageEnrollment(t, st, "auth-codex", "enroll-codex", "pool-codex", domain.HarnessClientCodexCLI, at)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		identity, err := tx.GetAuthIdentity(t.Context(), "auth-off")
		if err != nil {
			return err
		}
		identity.Enabled = false
		return tx.RecordAuthIdentity(t.Context(), identity, at.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}

	token, err := runnerio.NewSetupToken([]byte(authAddTestToken))
	if err != nil {
		t.Fatal(err)
	}
	var read []string
	discoverErr := error(nil)
	var logs bytes.Buffer
	observedAt := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	refresh := modelCatalogRefresh{
		store: st,
		readHostToken: func(_ context.Context, id domain.ClientEnrollmentID, ordinal int) (runnerio.SetupToken, error) {
			read = append(read, string(id))
			if ordinal != 1 {
				t.Errorf("read %s generation %d, want the current one", id, ordinal)
			}
			return token, nil
		},
		discoverClaude: func(context.Context, runnerio.SetupToken) (runnerio.ModelReport, error) {
			return discoveredReport("opus", "sonnet"), discoverErr
		},
		now:    func() time.Time { return observedAt },
		logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	refresh.run(t.Context())
	if !slices.Equal(read, []string{"enroll-claude"}) {
		t.Fatalf("read tokens for %v, want only the enabled Claude enrollment", read)
	}
	catalog, err := readModelCatalog(t, st, "enroll-claude")
	if err != nil {
		t.Fatal(err)
	}
	if !catalog.ObservedAt.Equal(observedAt) || len(catalog.Models) != 2 {
		t.Fatalf("catalog = %+v", catalog)
	}

	discoverErr = errors.New("probe failed")
	refresh.now = func() time.Time { return observedAt.Add(time.Hour) }
	refresh.run(t.Context())
	kept, err := readModelCatalog(t, st, "enroll-claude")
	if err != nil || !kept.ObservedAt.Equal(observedAt) {
		t.Fatalf("after a failed refresh: catalog = %+v, err = %v; want the last one kept", kept, err)
	}
	if !strings.Contains(logs.String(), "model discovery failed") || !strings.Contains(logs.String(), "enroll-claude") {
		t.Fatalf("logs = %s", logs.String())
	}
}

func TestModelCatalogRefreshSettlesTheDispatchHold(t *testing.T) {
	t.Parallel()
	token, err := runnerio.NewSetupToken([]byte(authAddTestToken))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		closeStore bool
		cancel     bool
	}{
		"all targets done":   {},
		"targets unreadable": {closeStore: true},
		"context ended":      {cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			seedUsageEnrollment(t, st, "auth-claude", "enroll-claude", "pool-claude",
				domain.HarnessClientClaudeCode, time.Now().UTC().Add(-time.Hour))
			hold := make(chan struct{})
			held := func() bool {
				select {
				case <-hold:
					return false
				default:
					return true
				}
			}
			discovered := false
			refresh := modelCatalogRefresh{
				store: st,
				readHostToken: func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
					return token, nil
				},
				discoverClaude: func(context.Context, runnerio.SetupToken) (runnerio.ModelReport, error) {
					discovered = true
					if !held() {
						t.Error("the dispatch hold closed before the probe ran")
					}
					return discoveredReport("opus"), nil
				},
				now: time.Now, logger: slog.New(slog.DiscardHandler),
				settled: sync.OnceFunc(func() { close(hold) }),
			}
			ctx := t.Context()
			if tc.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if tc.closeStore {
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
			}
			refresh.run(ctx)
			if held() {
				t.Fatal("the pass ended with the dispatch hold open")
			}
			if wantProbe := !tc.closeStore && !tc.cancel; discovered != wantProbe {
				t.Fatalf("probe ran = %v, want %v", discovered, wantProbe)
			}
		})
	}
}

func TestModelDiscoveryCLIPrefersTheCordonThenTheJudgments(t *testing.T) {
	t.Parallel()
	judgment := claudeinference.Config{Binary: "/opt/judgment/claude", SHA256: strings.Repeat("a", 64)}
	cordon := claudeinference.Config{Binary: "/opt/cordon/claude", SHA256: strings.Repeat("b", 64)}
	var cfg ClaudeDriverConfig
	if got, ok := modelDiscoveryCLI(cfg); ok {
		t.Fatalf("no CLI configured = %+v, want none", got)
	}
	cfg.Judgments.CLI = judgment
	if got, ok := modelDiscoveryCLI(cfg); !ok || got != judgment {
		t.Fatalf("judgment CLI only = %+v, %t", got, ok)
	}
	cfg.Cordon.AgentCLI, cfg.Cordon.AgentCLISHA256 = cordon.Binary, cordon.SHA256
	if got, ok := modelDiscoveryCLI(cfg); !ok || got != cordon {
		t.Fatalf("both CLIs = %+v, %t; want the cordon's", got, ok)
	}
}

func discoveryCLI(marker string) []byte {
	return []byte(`#!/bin/sh
: > '` + marker + `'
if [ "$1" = --version ]; then echo '2.1.346 (Claude Code)'; exit 0; fi
printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"freeside-model-discovery",` +
		`"response":{"models":[{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus 5.5"}]}}}'
`)
}

func writeRetainedClaude(t *testing.T, state, digest string, body []byte) {
	t.Helper()
	path := filepath.Join(state, "cordon-tools", digest, "claude")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, path, body, 0o500)
}

func claudeDiscoveryWith(t *testing.T, state, configured, digest string) func() (runnerio.ModelReport, error) {
	t.Helper()
	var cfg ClaudeDriverConfig
	cfg.StateDir, cfg.Cordon.AgentCLI, cfg.Cordon.AgentCLISHA256 = state, configured, digest
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	refresh := newModelCatalogRefresh(st, cfg, nil, nil, nil, slog.New(slog.DiscardHandler))
	token, err := runnerio.NewSetupToken([]byte(authAddTestToken))
	if err != nil {
		t.Fatal(err)
	}
	return func() (runnerio.ModelReport, error) { return refresh.discoverClaude(t.Context(), token) }
}

func TestClaudeModelDiscoveryRunsTheRetainedBuildAfterItsSourceIsGone(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	approved := discoveryCLI(filepath.Join(t.TempDir(), "ran"))
	digest := contentaddr.Hex(contentaddr.Sum(approved))
	discover := claudeDiscoveryWith(t, state, filepath.Join(t.TempDir(), "claude"), digest)
	writeRetainedClaude(t, state, digest, approved)
	report, err := discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Models) != 1 || report.Models[0].ID != "opus" {
		t.Fatalf("report = %+v, want opus", report)
	}
}

func TestClaudeModelDiscoveryRunsOnlyThePinnedBytes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		retainedMatches, configuredMatches bool
	}{
		"the configured path changed": {retainedMatches: true},
		"the retained copy changed":   {configuredMatches: true},
		"both changed":                {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state, markers := t.TempDir(), t.TempDir()
			approvedRan, otherRan := filepath.Join(markers, "approved"), filepath.Join(markers, "other")
			approved, other := discoveryCLI(approvedRan), discoveryCLI(otherRan)
			digest := contentaddr.Hex(contentaddr.Sum(approved))
			bytesFor := func(matches bool) []byte {
				if matches {
					return approved
				}
				return other
			}
			writeRetainedClaude(t, state, digest, bytesFor(tc.retainedMatches))
			configured := filepath.Join(t.TempDir(), "claude")
			execfixture.Write(t, configured, bytesFor(tc.configuredMatches), 0o700)

			_, err := claudeDiscoveryWith(t, state, configured, digest)()
			wantRun := tc.retainedMatches || tc.configuredMatches
			if (err == nil) != wantRun {
				t.Errorf("discovery = %v, want success %t", err, wantRun)
			}
			if _, err := os.Stat(approvedRan); (err == nil) != wantRun {
				t.Errorf("the approved build ran = %t, want %t", err == nil, wantRun)
			}
			if _, err := os.Stat(otherRan); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("bytes that don't match the pin ran: %v", err)
			}
		})
	}
}

func TestModelCatalogRefreshWithoutAHostCLIKeepsTheClaudeCatalog(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	seedUsageEnrollment(t, st, "auth-claude", "enroll-claude", "pool-claude", domain.HarnessClientClaudeCode, at)
	if _, err := RecordModelCatalog(t.Context(), st, discoveredReport("opus"), "enroll-claude",
		func() time.Time { return at }); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	refuse := func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
		t.Error("read a Claude token with no CLI to use it")
		return runnerio.SetupToken{}, errors.New("unexpected read")
	}
	modelCatalogRefresh{
		store: st, readHostToken: refuse,
		now: time.Now, logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}.run(t.Context())
	catalog, err := readModelCatalog(t, st, "enroll-claude")
	if err != nil || !catalog.ObservedAt.Equal(at) {
		t.Fatalf("catalog = %+v, %v; want the one from %s", catalog, err, at)
	}
	if !strings.Contains(logs.String(), "Claude model discovery skipped") {
		t.Fatalf("logs = %s", logs.String())
	}
}
