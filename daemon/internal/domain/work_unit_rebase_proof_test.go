package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func validRebaseProof() domain.WorkUnitRebaseProof {
	return domain.WorkUnitRebaseProof{
		UnitID: "workunit-run-1", RepositoryID: 84958515, PRNumber: 450,
		ReviewedBaseSHA: "facefeed", ReviewedHeadSHA: "cafebabe", ProvenHeadSHA: "c0ffee00",
		ReviewedTreeSHA: "feedf00d", Proven: true,
		RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func TestWorkUnitRebaseProofValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*domain.WorkUnitRebaseProof)
		wantErr error
	}{
		{"proves the reviewed head itself", func(p *domain.WorkUnitRebaseProof) {
			p.ProvenHeadSHA = p.ReviewedHeadSHA
		}, domain.ErrRebaseProofInconsistent},
		{"proven without a tree", func(p *domain.WorkUnitRebaseProof) { p.ReviewedTreeSHA = "" }, domain.ErrRebaseProofInconsistent},
		{"proven with a failure", func(p *domain.WorkUnitRebaseProof) { p.Detail = "tree differs" }, domain.ErrRebaseProofInconsistent},
		{"refused without a failure", func(p *domain.WorkUnitRebaseProof) { p.Proven = false }, domain.ErrRebaseProofInconsistent},
		{"oversized detail", func(p *domain.WorkUnitRebaseProof) {
			p.Proven, p.Detail = false, strings.Repeat("x", domain.WorkUnitRebaseProofDetailLimit+1)
		}, domain.ErrRebaseProofInconsistent},
		{"landing base without its tree", func(p *domain.WorkUnitRebaseProof) {
			p.LandingBaseSHA = "ba5eba11"
		}, domain.ErrRebaseProofInconsistent},
		{"landing tree without its base", func(p *domain.WorkUnitRebaseProof) {
			p.LandingTreeSHA = "7ee7ee77"
		}, domain.ErrRebaseProofInconsistent},
		{"landing base is the reviewed base", func(p *domain.WorkUnitRebaseProof) {
			p.LandingBaseSHA, p.LandingTreeSHA = p.ReviewedBaseSHA, "7ee7ee77"
		}, domain.ErrRebaseProofInconsistent},
		{"landing base is the proven head", func(p *domain.WorkUnitRebaseProof) {
			p.LandingBaseSHA, p.LandingTreeSHA = p.ProvenHeadSHA, "7ee7ee77"
		}, domain.ErrRebaseProofInconsistent},
		{"landing base without the reviewed tree", func(p *domain.WorkUnitRebaseProof) {
			p.Proven, p.ReviewedTreeSHA, p.Detail = false, "", "refused"
			p.LandingBaseSHA, p.LandingTreeSHA = "ba5eba11", "7ee7ee77"
		}, domain.ErrRebaseProofInconsistent},
		{"detail not UTF-8", func(p *domain.WorkUnitRebaseProof) {
			p.Proven, p.Detail = false, "\xff"
		}, domain.ErrRebaseProofInconsistent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proof := validRebaseProof()
			tc.mutate(&proof)
			if err := proof.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
	t.Run("refusal before the merge was computed is valid", func(t *testing.T) {
		proof := validRebaseProof()
		proof.Proven, proof.ReviewedTreeSHA, proof.Detail = false, "", "the reviewed head is unavailable"
		if err := proof.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
	})
	t.Run("a newer landing base is valid proven or refused", func(t *testing.T) {
		proof := validRebaseProof()
		proof.LandingBaseSHA, proof.LandingTreeSHA = "ba5eba11", "7ee7ee77"
		if err := proof.Validate(); err != nil {
			t.Fatalf("proven: Validate() = %v, want nil", err)
		}
		proof.Proven, proof.Detail = false, "range-diff does not pair the reviewed commits as identical"
		if err := proof.Validate(); err != nil {
			t.Fatalf("refused: Validate() = %v, want nil", err)
		}
	})
}
