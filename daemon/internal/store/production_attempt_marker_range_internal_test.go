package store

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func enqueueSpecificationMarkerKeys(t *testing.T, st *Store, keys ...string) {
	t.Helper()
	ctx := t.Context()
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		for _, key := range keys {
			if _, _, err := tx.EnqueueOutbox(
				ctx, key, string(domain.SpecificationInvocationRequestedKind), []byte(`{}`),
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("enqueue specification marker keys: %v", err)
	}
}

func explainSpecificationMarkerKeysPlan(t *testing.T, ctx context.Context, st *Store) []string {
	t.Helper()
	lower, upper := specificationMarkerKeyRange(domain.RunID("run-specification-plan"))
	rows, err := st.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+specificationMarkerKeysQuery,
		string(domain.SpecificationInvocationRequestedKind), lower, upper)
	if err != nil {
		t.Fatalf("explain query plan: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var details []string
	for rows.Next() {
		var (
			id, parent, notused int
			detail              string
		)
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate query plan: %v", err)
	}
	return details
}

func assertSpecificationMarkerKeysIndexPlan(t *testing.T, details []string) {
	t.Helper()
	if len(details) != 1 {
		t.Fatalf("plan rows = %q, want 1 row", details)
	}
	detail := details[0]
	if strings.HasPrefix(detail, "SCAN") {
		t.Fatalf("plan uses scan: %q", detail)
	}
	if !strings.Contains(detail, "sqlite_autoindex_outbox_1") ||
		!strings.Contains(detail, "idempotency_key>? AND idempotency_key<?") {
		t.Fatalf("plan = %q, want sqlite_autoindex_outbox_1 key-range search", detail)
	}
}

func TestSpecificationMarkerKeysQueryUsesUniqueIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	assertSpecificationMarkerKeysIndexPlan(t, explainSpecificationMarkerKeysPlan(t, ctx, st))
	if _, err := st.db.ExecContext(ctx, `CREATE INDEX test_outbox_kind ON outbox (kind, status, id)`); err != nil {
		t.Fatalf("create kind index: %v", err)
	}
	assertSpecificationMarkerKeysIndexPlan(t, explainSpecificationMarkerKeysPlan(t, ctx, st))
}

func TestSpecificationMarkerKeysMatchesExactPrefix(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	runID := domain.RunID("run-specification-a_b")
	iter1 := string(domain.SpecificationInvocationID(runID, 1))
	iter9 := string(domain.SpecificationInvocationID(runID, 9))
	iter10 := string(domain.SpecificationInvocationID(runID, 10))
	iter123 := string(domain.SpecificationInvocationID(runID, 123))
	prefix := domain.SpecificationInvocationIDPrefix(runID)
	exactUpper := strings.TrimSuffix(prefix, "-") + "."
	pastUpper := exactUpper + "1"
	sharedPrefix := string(domain.SpecificationInvocationID(domain.RunID("run-specification-a_b-2"), 1))
	enqueueSpecificationMarkerKeys(t, st,
		iter10,
		iter123,
		iter9,
		iter1,
		strings.ToUpper(iter1),
		string(domain.SpecificationInvocationID(domain.RunID("run-specification-axb"), 1)),
		exactUpper,
		pastUpper,
		sharedPrefix,
	)
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		_, _, err := tx.EnqueueOutbox(
			ctx, string(domain.SpecificationInvocationID(runID, 2)),
			string(domain.ProductionInvocationRequestedKind), []byte(`{}`),
		)
		return err
	}); err != nil {
		t.Fatalf("enqueue other-kind key: %v", err)
	}

	var (
		gotKeys []string
		first   string
		found   bool
	)
	if err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		gotKeys, err = tx.specificationMarkerKeys(ctx, runID)
		if err != nil {
			return err
		}
		first, found, err = tx.FirstSpecificationMarkerKey(ctx, runID)
		return err
	}); err != nil {
		t.Fatalf("read specification marker keys: %v", err)
	}

	wantKeys := []string{iter1, iter9, iter10, iter123, sharedPrefix}
	slices.Sort(gotKeys)
	slices.Sort(wantKeys)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("specificationMarkerKeys = %q, want %q", gotKeys, wantKeys)
	}
	if !found || first != iter1 {
		t.Fatalf("FirstSpecificationMarkerKey = (%q, %v), want (%q, true)", first, found, iter1)
	}
}

func TestSpecificationMarkerKeysMatchesGeneratedRunID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	runID := domain.SpecificationRunIDForImplementation(domain.RunID("run-impl-generated"))
	wantKeys := []string{
		string(domain.SpecificationInvocationID(runID, 1)),
		string(domain.SpecificationInvocationID(runID, 10)),
		string(domain.SpecificationInvocationID(runID, math.MaxInt32)),
	}
	enqueueSpecificationMarkerKeys(t, st, wantKeys...)

	var gotKeys []string
	if err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		gotKeys, err = tx.specificationMarkerKeys(ctx, runID)
		return err
	}); err != nil {
		t.Fatalf("read generated specification marker keys: %v", err)
	}

	slices.Sort(gotKeys)
	slices.Sort(wantKeys)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("specificationMarkerKeys = %q, want %q", gotKeys, wantKeys)
	}
}
