package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func setPoolLimitIdentity(id domain.AuthIdentityID, provider domain.AuthProvider) domain.AuthIdentity {
	return domain.AuthIdentity{
		ID: id, Provider: provider, AuthStoreMutationLease: true,
		AccountBinding: "account-" + string(id), UsagePool: "pool-" + string(id), Budget: 500,
		Enabled: true, CostOwner: "owner-" + string(id),
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "freeside-auth-" + string(id), RefreshStrategy: domain.RefreshOnDemand,
		},
	}
}

func recordSetPoolLimitIdentities(t *testing.T, st *store.Store, identities ...domain.AuthIdentity) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		for _, identity := range identities {
			if err := tx.RecordAuthIdentity(t.Context(), identity, time.Now().UTC().Add(-time.Minute)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func runSetPoolLimit(t *testing.T, ctx context.Context, args ...string) (setPoolLimitResult, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := runSetPoolLimitCommand(ctx, args, &stdout, io.Discard)
	var result setPoolLimitResult
	if err == nil {
		if decodeErr := json.Unmarshal(stdout.Bytes(), &result); decodeErr != nil {
			t.Fatalf("decode %q: %v", stdout.String(), decodeErr)
		}
	}
	return result, err
}

func TestSetPoolLimitUsesRunningDaemonStore(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	recordSetPoolLimitIdentities(t, h.Store,
		setPoolLimitIdentity("claude-writer", "claude"), setPoolLimitIdentity("codex-reviewer", "openai"))
	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("unexpected direct store open")
		}))

	before, err := h.Store.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runSetPoolLimit(t, ctx,
		"-db", dbPath, "-pool", "pool-claude-writer", "-max-parallel-executions", "8")
	if err != nil {
		t.Fatal(err)
	}
	after, err := h.Store.ServerState(ctx)
	if err != nil || after.Revision <= before.Revision {
		t.Fatalf("revision after CLI: %+v, %v", after, err)
	}
	if !result.Recorded || result.MaxParallelExecutions != 8 {
		t.Fatalf("result = %#v", result)
	}
	result, err = runSetPoolLimit(t, ctx,
		"-db", dbPath, "-pool", "pool-claude-writer", "-max-calls-per-site", "3")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Recorded || result.MaxCallsPerSite != 3 || result.MaxParallelExecutions != 8 {
		t.Fatalf("call limit result = %#v", result)
	}
	if _, err := runSetPoolLimit(t, ctx,
		"-db", dbPath, "-pool", "missing", "-max-parallel-executions", "8",
	); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("forwarded refusal = %v", err)
	}
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		pool, err := tx.GetUsagePool(t.Context(), "pool-claude-writer")
		if err == nil && (pool.MaxParallelExecutions != 8 || pool.MaxCallsPerSite != 3) {
			t.Errorf("running daemon store limits = %d launches, %d calls; want 8 and 3",
				pool.MaxParallelExecutions, pool.MaxCallsPerSite)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result, err = runSetPoolLimit(t, ctx, "-db", dbPath, "-pool", "pool-claude-writer", "-max-parallel-executions=unlimited", "-max-calls-per-site", "2")
	if err != nil || !result.Recorded || result.MaxParallelExecutions != domain.UnlimitedLaunches || result.MaxCallsPerSite != 2 {
		t.Fatalf("clear running: %+v %v", result, err)
	}
}

func TestSetPoolLimitStoppedDaemonPreservesOmittedFields(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, path, store.Options{})
	recordSetPoolLimitIdentities(t, st, setPoolLimitIdentity("writer", "claude"))
	before, err := st.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"-db", path, "-pool", "pool-writer", "-max-parallel-executions", "8", "-max-calls-per-site", "3"}
	updated, err := runSetPoolLimit(t, t.Context(), args...)
	if err != nil || !updated.Recorded || updated.MaxParallelExecutions != 8 || updated.MaxCallsPerSite != 3 {
		t.Fatalf("stopped update: %+v %v", updated, err)
	}
	noop, err := runSetPoolLimit(t, t.Context(), args[:6]...)
	if err != nil || noop.Recorded || noop.MaxCallsPerSite != 3 {
		t.Fatalf("stopped no-op: %+v %v", noop, err)
	}
	for _, invalid := range []string{"-1", "-2", "0", "1.2", "Unlimited", "9223372036854775808"} {
		args[5] = invalid
		if _, err := runSetPoolLimit(t, t.Context(), args...); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
	args[5] = "unlimited"
	restored, err := runSetPoolLimit(t, t.Context(), args[:6]...)
	if err != nil || !restored.Recorded || restored.MaxParallelExecutions != domain.UnlimitedLaunches || restored.PreviousMaxParallelExecutions != 8 || restored.MaxCallsPerSite != 3 {
		t.Fatalf("restore stopped: %+v %v", restored, err)
	}
	if got := runAuthListForTest(t, path).Identities[0]; got.MaxParallelExecutions != restored.MaxParallelExecutions || got.MaxCallsPerSite != restored.MaxCallsPerSite {
		t.Fatalf("auth list limits: %+v", got)
	}
	reopened, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	after, err := reopened.ServerState(t.Context())
	if err != nil || after.Revision <= before.Revision {
		t.Fatalf("stopped revision: %+v %v", after, err)
	}
}
