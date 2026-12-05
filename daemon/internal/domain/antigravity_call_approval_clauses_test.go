package domain_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestValidateAntigravityCallKindsAcceptsNilAndEmptyAsNone(t *testing.T) {
	t.Parallel()
	for name, kinds := range map[string][]domain.AntigravityCallKind{
		"nil":   nil,
		"empty": {},
	} {
		if err := domain.ValidateAntigravityCallKinds(kinds); err != nil {
			t.Errorf("%s kinds: error = %v, want none", name, err)
		}
	}
}
