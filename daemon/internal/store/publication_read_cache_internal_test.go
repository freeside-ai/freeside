package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestPublicationReadPathDistinguishesAncestry(t *testing.T) {
	t.Parallel()
	paths := [][]string{
		{"successor"},
		{"ready", "successor"},
		{"other", "successor"},
		{"a", "bc", "successor"},
		{"ab", "c", "successor"},
		{"1:a", "successor"},
		{"a:1", "successor"},
		{"a/b", "c", "successor"},
		{"a", "b/c", "successor"},
	}
	seen := make(map[string]bool)
	for _, path := range paths {
		var previous string
		for repeat := range 2 {
			ctx := t.Context()
			for _, key := range path {
				var err error
				ctx, err = publicationReadContext(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
			}
			key := publicationReadPath(ctx)
			if repeat == 0 {
				if seen[key] {
					t.Fatalf("different ancestry shared a cache key: %v", path)
				}
				seen[key] = true
				previous = key
			} else if key != previous {
				t.Fatal("equivalent ancestry depended on context allocation")
			}
			if _, err := publicationReadContext(ctx, path[0]); !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("cycle in ancestry was accepted: %v", err)
			}
		}
	}
}

func TestPublicationReadCacheLifetimeAndFailures(t *testing.T) {
	t.Parallel()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	for range 2 {
		if err := st.Read(t.Context(), func(tx *ReadTx) error {
			if tx.publicationSuccessorReads == nil || len(tx.publicationSuccessorReads) != 0 {
				t.Fatal("read did not begin with an empty publication cache")
			}
			for range 2 {
				if _, err := tx.GetPublicationSuccessor(t.Context(), "missing-run", "missing-publication"); !errors.Is(err, ErrNotFound) {
					t.Fatalf("missing successor: %v", err)
				}
			}
			if len(tx.publicationSuccessorReads) != 0 {
				t.Fatal("failed publication read was retained")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(tx *ReadTx) error {
		if tx.publicationSuccessorReads != nil {
			t.Fatal("write transaction can reuse stale publication authority")
		}
		return nil
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error { return check(&tx.ReadTx) }); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *InternalTx) error { return check(&tx.ReadTx) }); err != nil {
		t.Fatal(err)
	}
}

func TestPublicationReadCacheIsolatesReentryMutation(t *testing.T) {
	t.Parallel()
	f := seedReentry(t, domain.ReadinessInvalidationBaseAdvanced, reentryOptions{})
	if err := f.record(t, f.authority); err != nil {
		t.Fatal(err)
	}
	want := *f.authority.Reentry
	if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
		first, err := tx.GetPublicationSuccessor(t.Context(), f.authority.RunID, f.authority.PublicationID())
		if err != nil {
			t.Fatalf("first read: %v", err)
		}
		if first.Reentry == nil || *first.Reentry != want {
			t.Fatalf("first read Reentry = %+v, want %+v", first.Reentry, want)
		}
		first.Reentry.Reason = domain.ReadinessInvalidationHeadChanged
		first.Reentry.BaseSHA = "mutated-base-1"
		first.Reentry.HeadSHA = "mutated-head-1"

		second, err := tx.GetPublicationSuccessor(t.Context(), f.authority.RunID, f.authority.PublicationID())
		if err != nil {
			t.Fatalf("second read: %v", err)
		}
		if second.Reentry == nil || second.Reentry == first.Reentry || *second.Reentry != want {
			t.Fatalf("second read Reentry = %+v (same ptr=%v), want distinct copy of %+v", second.Reentry, second.Reentry == first.Reentry, want)
		}
		second.Reentry.Reason = domain.ReadinessInvalidationHeadChanged
		second.Reentry.BaseSHA = "mutated-base-2"
		second.Reentry.HeadSHA = "mutated-head-2"

		third, err := tx.GetPublicationSuccessor(t.Context(), f.authority.RunID, f.authority.PublicationID())
		if err != nil {
			t.Fatalf("third read: %v", err)
		}
		if third.Reentry == nil || third.Reentry == first.Reentry || third.Reentry == second.Reentry || *third.Reentry != want {
			t.Fatalf("third read Reentry = %+v (same as first=%v, second=%v), want distinct copy of %+v",
				third.Reentry, third.Reentry == first.Reentry, third.Reentry == second.Reentry, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func isScalarKind(k reflect.Kind) bool {
	switch k {
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64,
		reflect.String:
		return true
	default:
		return false
	}
}

func TestPublicationSuccessorCacheKnowsEveryNonScalarField(t *testing.T) {
	t.Parallel()
	reentryType := reflect.TypeFor[*domain.PublicationSuccessorReentry]()
	successorType := reflect.TypeFor[domain.PublicationSuccessor]()
	sawReentry := false
	for i := range successorType.NumField() {
		field := successorType.Field(i)
		if field.Name == "Reentry" && field.Type == reentryType {
			sawReentry = true
			continue
		}
		if !isScalarKind(field.Type.Kind()) {
			t.Fatalf("PublicationSuccessor.%s has non-scalar type %s; update clonePublicationSuccessor", field.Name, field.Type)
		}
	}
	if !sawReentry {
		t.Fatal("PublicationSuccessor.Reentry field missing or changed type")
	}
	reentryElem := reflect.TypeFor[domain.PublicationSuccessorReentry]()
	for i := range reentryElem.NumField() {
		field := reentryElem.Field(i)
		if !isScalarKind(field.Type.Kind()) {
			t.Fatalf("PublicationSuccessorReentry.%s has non-scalar type %s; update clonePublicationSuccessor", field.Name, field.Type)
		}
	}
	cloned := clonePublicationSuccessor(domain.PublicationSuccessor{RunID: "run-nil-reentry"})
	if cloned.Reentry != nil || cloned.RunID != "run-nil-reentry" {
		t.Fatalf("clonePublicationSuccessor(nil Reentry) = %+v, want nil Reentry and preserved RunID", cloned)
	}
}
