package storetest

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var template = sync.OnceValues(func() ([]byte, error) {
	return store.TemplateDatabase(context.Background())
})

func Open(t testing.TB, path string, opts store.Options) *store.Store {
	t.Helper()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		Copy(t, path)
	} else if err != nil {
		t.Fatalf("stat store path: %v", err)
	}
	s, err := store.Open(t.Context(), path, opts)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return s
}

func Copy(t testing.TB, path string) {
	t.Helper()
	data, err := template()
	if err != nil {
		t.Fatalf("build store template: %v", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("create store copy: %v", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		t.Fatalf("copy store template: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close store copy: %v", err)
	}
}

func RecordIdentityOnPool(
	ctx context.Context, tx *store.WriteTx, identity domain.AuthIdentity, limit int, at time.Time,
) error {
	if err := tx.RecordUsagePool(ctx, domain.UsagePool{
		ID: identity.EffectiveUsagePool(), Provider: identity.Provider, MaxParallelExecutions: limit, MaxCallsPerSite: 1,
	}, at); err != nil {
		return err
	}
	return tx.RecordAuthIdentity(ctx, identity, at)
}
