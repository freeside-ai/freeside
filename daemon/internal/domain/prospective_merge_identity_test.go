package domain_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func reentryMerge() domain.ProspectiveMergeIdentity {
	return domain.ProspectiveMergeIdentity{BaseSHA: "base-2", HeadSHA: "head-1", MergeSHA: "merge-1"}
}

func TestProspectiveMergeIdentityValidation(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		mutate  func(*domain.ProspectiveMergeIdentity)
		wantErr error
	}{
		"no base":       {func(m *domain.ProspectiveMergeIdentity) { m.BaseSHA = "" }, domain.ErrEmptyField},
		"no head":       {func(m *domain.ProspectiveMergeIdentity) { m.HeadSHA = "" }, domain.ErrEmptyField},
		"no merge":      {func(m *domain.ProspectiveMergeIdentity) { m.MergeSHA = "" }, domain.ErrEmptyField},
		"head is base":  {func(m *domain.ProspectiveMergeIdentity) { m.HeadSHA = m.BaseSHA }, domain.ErrProspectiveMergeIdentityInconsistent},
		"merge is base": {func(m *domain.ProspectiveMergeIdentity) { m.MergeSHA = m.BaseSHA }, domain.ErrProspectiveMergeIdentityInconsistent},
		"merge is head": {func(m *domain.ProspectiveMergeIdentity) { m.MergeSHA = m.HeadSHA }, domain.ErrProspectiveMergeIdentityInconsistent},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			merge := reentryMerge()
			test.mutate(&merge)
			if err := merge.Validate(); !errors.Is(err, test.wantErr) {
				t.Fatalf("Validate() error = %v, want %v", err, test.wantErr)
			}
		})
	}
}
