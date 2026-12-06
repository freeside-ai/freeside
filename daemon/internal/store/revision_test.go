package store_test

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestWriteIncrementsRevisionOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})

	before, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	if before.Revision != 0 {
		t.Fatalf("fresh revision = %d, want 0", before.Revision)
	}
	if before.SyncEpoch == "" {
		t.Fatal("fresh store has an empty sync_epoch, want Open to seed one")
	}

	err = s.Write(ctx, func(tx *store.WriteTx) error {
		for range 2 {
			if _, err := tx.ServerState(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	after, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	if after.Revision != before.Revision+1 {
		t.Fatalf("revision after one Write = %d, want %d", after.Revision, before.Revision+1)
	}

	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, "cmd-1", "AgentInvocationRequested", nil)
		return err
	}); err != nil {
		t.Fatalf("WriteInternal: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error { return nil }); err != nil {
		t.Fatalf("Read: %v", err)
	}
	final, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	if final.Revision != after.Revision {
		t.Fatalf("revision after WriteInternal and Read = %d, want unchanged %d", final.Revision, after.Revision)
	}
}

func TestNewEpoch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})

	before, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	after, err := s.NewEpoch(ctx)
	if err != nil {
		t.Fatalf("NewEpoch: %v", err)
	}
	if after.SyncEpoch == "" || after.SyncEpoch == before.SyncEpoch {
		t.Fatalf("NewEpoch produced %q from %q, want a fresh non-empty epoch", after.SyncEpoch, before.SyncEpoch)
	}
	if after.Revision != before.Revision {
		t.Fatalf("NewEpoch changed revision %d -> %d, want unchanged", before.Revision, after.Revision)
	}
}

func TestEpochSurvivesReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := tempDBPath(t)
	s := storetest.Open(t, path, store.Options{})
	first, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s = storetest.Open(t, path, store.Options{})
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	second, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	if second.SyncEpoch != first.SyncEpoch {
		t.Fatalf("epoch changed across reopen %q -> %q, want stable", first.SyncEpoch, second.SyncEpoch)
	}
}
