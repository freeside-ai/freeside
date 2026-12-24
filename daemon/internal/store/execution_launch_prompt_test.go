package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestLaunchPromptBindingRecordReplaceAndLookup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetLaunchPromptBinding(ctx, f.admission.InvocationID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetLaunchPromptBinding(absent) = %v, want ErrNotFound", err)
	}

	first := domain.LaunchPromptBinding{
		InvocationID: f.admission.InvocationID,
		PromptDigest: domain.Digest(contentaddr.Sum([]byte("prompt v1"))),
		BoundAt:      time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
	}
	record := func(b domain.LaunchPromptBinding) error {
		return s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordLaunchPromptBinding(ctx, b)
		})
	}
	if err := record(first); err != nil {
		t.Fatalf("RecordLaunchPromptBinding: %v", err)
	}
	if err := record(first); err != nil {
		t.Fatalf("identical replay must converge: %v", err)
	}

	var got domain.LaunchPromptBinding
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetLaunchPromptBinding(ctx, f.admission.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("GetLaunchPromptBinding: %v", err)
	}
	if got != first {
		t.Fatalf("round-tripped binding = %+v, want %+v", got, first)
	}

	second := domain.LaunchPromptBinding{
		InvocationID: f.admission.InvocationID,
		PromptDigest: domain.Digest(contentaddr.Sum([]byte("prompt v2"))),
		BoundAt:      first.BoundAt.Add(time.Minute),
	}
	if err := record(second); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("RecordLaunchPromptBinding(conflict) = %v, want ErrImmutableConflict", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReplaceLaunchPromptBinding(ctx, second)
	}); err != nil {
		t.Fatalf("ReplaceLaunchPromptBinding: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetLaunchPromptBinding(ctx, f.admission.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("GetLaunchPromptBinding(replaced): %v", err)
	}
	if got != second {
		t.Fatalf("replaced binding = %+v, want %+v", got, second)
	}

	unknown := first
	unknown.InvocationID = "inv-unknown"
	if err := record(unknown); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("RecordLaunchPromptBinding(unknown invocation) = %v, want ErrNotFound", err)
	}
	badDigest := first
	badDigest.PromptDigest = "not-a-digest"
	if err := record(badDigest); !errors.Is(err, domain.ErrInvalidDigest) {
		t.Fatalf("RecordLaunchPromptBinding(bad digest) = %v, want ErrInvalidDigest", err)
	}
}
