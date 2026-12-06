package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestProductionRunIDFromInvocationIDRefusesKeysTheLaneCannotDerive(t *testing.T) {
	t.Parallel()
	for key, want := range map[domain.InvocationID]domain.RunID{
		"inv-implement-run-1":     "run-1",
		"verify-production-run-1": "",
		"inv-implement-":          "",
	} {
		got, ok := productionRunIDFromInvocationID(key)
		if got != want || ok != (want != "") {
			t.Errorf("productionRunIDFromInvocationID(%q) = %q, %v; want %q, %v", key, got, ok, want, want != "")
		}
	}
}
