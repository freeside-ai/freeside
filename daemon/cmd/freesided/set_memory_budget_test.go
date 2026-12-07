package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func runSetMemoryBudget(t *testing.T, ctx context.Context, args ...string) (setMemoryBudgetResult, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := runSetMemoryBudgetCommand(ctx, args, &stdout, io.Discard)
	var result setMemoryBudgetResult
	if err == nil {
		if decodeErr := json.Unmarshal(stdout.Bytes(), &result); decodeErr != nil {
			t.Fatalf("decode %q: %v", stdout.String(), decodeErr)
		}
	}
	return result, err
}

func recordedMemoryBudget(t *testing.T, st *store.Store) (int, bool) {
	t.Helper()
	var (
		budgetMiB int
		recorded  bool
	)
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		budgetMiB, recorded, err = tx.MemoryBudget(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return budgetMiB, recorded
}

func TestSetMemoryBudgetUsesRunningDaemonStore(t *testing.T) {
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
	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("unexpected direct store open")
		}))

	result, err := runSetMemoryBudget(t, ctx, "-db", dbPath, "-memory-budget-mib", "6144")
	if err != nil {
		t.Fatal(err)
	}
	if result != (setMemoryBudgetResult{MemoryBudgetMiB: 6144, Recorded: true}) {
		t.Fatalf("result = %#v", result)
	}
	if got, recorded := recordedMemoryBudget(t, h.Store); !recorded || got != 6144 {
		t.Fatalf("running daemon store budget = %d, %t; want 6144", got, recorded)
	}
}
