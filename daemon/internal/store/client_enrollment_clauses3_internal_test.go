package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRecordedAdmissionResolvesItsOwnGenerationAfterASuccessor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openAgentAdmissionStore(t)
	first := seedAgentClosure(t, s)
	admission := agentBoundAdmission(t, first)
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatalf("record admission on generation %d: %v", first.Ordinal, err)
	}
	leaseStart := time.Date(2026, 1, 2, 3, 2, 0, 0, time.UTC)
	rotated := enrollmentEntry(2)
	rotated.StoreManifestDigest = new(domain.Digest("sha256:" + strings.Repeat("c", 64)))
	var second domain.EnrollmentGeneration
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		if err := tx.ReleaseAuthStoreMutationLease(
			ctx, "auth-1", "inv-refresh", 1, leaseStart.Add(2*time.Minute)); err != nil {
			return err
		}
		if _, err := tx.AcquireAuthStoreMutationLeaseBound(
			ctx, "auth-1", "inv-refresh", &domain.LeaseGenerationBinding{
				EnrollmentID: "enroll-1", Generation: 1,
				AuthStoreVolume: "codex-store", StoreManifestDigest: new(enrollmentManifest),
			}, leaseStart.Add(3*time.Minute), leaseStart.Add(10*time.Minute)); err != nil {
			return err
		}
		var err error
		second, err = tx.AppendEnrollmentGeneration(ctx, rotated, leaseStart.Add(4*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("append a generation with another store manifest: %v", err)
	}
	if second.Ordinal == first.Ordinal || *second.StoreManifestDigest == *first.StoreManifestDigest {
		t.Fatalf("second generation %+v does not differ from the first %+v", second, first)
	}
	var got domain.ExecutionAdmission
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		got, err = tx.GetExecutionAdmission(ctx, admission.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("read an admission on generation %d once %d is current: %v", first.Ordinal, second.Ordinal, err)
	}
	if got.AgentBinding == nil || got.AgentBinding.EnrollmentGeneration != first.Ordinal {
		t.Fatalf("read binding = %+v, want generation %d", got.AgentBinding, first.Ordinal)
	}
}
