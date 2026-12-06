package domain_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestNewDuplicateSearchWithCandidatesRequiresConfidenceAndReason(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		mutate func(*domain.DuplicateSearchInput)
		want   error
	}{
		"empty confidence": {
			func(in *domain.DuplicateSearchInput) { in.Confidence = "" },
			domain.ErrInvalidAdjudicationConfidence,
		},
		"empty reason": {func(in *domain.DuplicateSearchInput) { in.Reason = "" }, domain.ErrEmptyField},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			input := duplicateSearchInput("")
			tc.mutate(&input)
			if _, err := domain.NewDuplicateSearch(input); !errors.Is(err, tc.want) {
				t.Fatalf("NewDuplicateSearch error = %v, want %v", err, tc.want)
			}
		})
	}
}
