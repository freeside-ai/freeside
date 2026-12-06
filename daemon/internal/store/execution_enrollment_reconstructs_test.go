package store

import (
	"context"
	"errors"
	"testing"
)

func TestAgentBoundAdmissionRefusesAnEnrollmentThatDoesNotReconstruct(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openAgentAdmissionStore(t)
	generation := seedAgentClosure(t, s)
	generation.EnrollmentID = "enroll-missing"
	admission := agentBoundAdmission(t, generation)
	err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("admission naming an enrollment with no record = %v, want %v", err, ErrNotFound)
	}
}
