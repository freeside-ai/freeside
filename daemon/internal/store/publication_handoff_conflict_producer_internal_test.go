package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestSuccessorProducerAdmitsTheHandoffConflictRemediationWithoutFindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := func(t *testing.T) (externalReviewFixture, domain.ReviewRecord, string) {
		t.Helper()
		f := seedHandoffConflict(t, nil)
		if err := f.record(f.authority); err != nil {
			t.Fatal(err)
		}
		producer := externalReviewFixture{}
		producer.st, producer.authority = f.st, f.authority
		var prior domain.ReviewRecord
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			var err error
			if producer.run, err = tx.GetRun(ctx, f.check.RunID); err != nil {
				return err
			}
			if producer.admission, err = tx.GetExecutionAdmission(ctx, "inv-handoff"); err != nil {
				return err
			}
			prior, err = tx.GetReviewRecord(ctx, f.authority.PriorReviewInvocationID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return producer, prior, f.check.TipSHA
	}
	for _, tc := range []struct {
		name    string
		edit    func(*domain.RemediationInvocationIntent)
		refused bool
	}{
		{name: "the prior review at the sealed tip"},
		{name: "a finding", refused: true, edit: func(r *domain.RemediationInvocationIntent) {
			r.FindingIDs = []domain.FindingID{"finding-1"}
		}},
		{name: "an adjudication", refused: true, edit: func(r *domain.RemediationInvocationIntent) {
			r.AdjudicationDigest = domain.Digest("sha256:" + strings.Repeat("a", 64))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, prior, tip := seed(t)
			produced := seedCycleRemediationProducer(t, f, prior, domain.FindingAdjudication{}, nil,
				func(r *domain.RemediationInvocationIntent) {
					r.BaseSHA = tip
					if tc.edit != nil {
						tc.edit(r)
					}
				})
			err := f.authenticateProducer(t, produced.id)
			if tc.refused && !errors.Is(err, domain.ErrParentKeyMismatch) || !tc.refused && err != nil {
				t.Fatalf("remediation with %s = %v, refused want %v", tc.name, err, tc.refused)
			}
		})
	}
}
