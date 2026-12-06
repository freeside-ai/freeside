package store

import (
	"errors"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRequireSimulatorFreeRefusalHoldsTheHostFullAtOne(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	addCapHost(t, st, "attic")
	if _, err := offerChecks(t, st, "1-a", domain.BackendUncordonedSimulatorHostProcess, nil, "attic"); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		err := tx.RequireSimulatorFree(t.Context(), domain.BackendUncordonedSimulatorHostProcess, "attic", "inv-other")
		var refusal *domain.CordonedLaunchCapError
		if !errors.Is(err, ErrSimulatorInUse) || !errors.As(err, &refusal) {
			t.Fatalf("gate = %v, want ErrSimulatorInUse joined to the cap refusal", err)
		}
		want := domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{fullHost("attic", 1, 1)}}
		if !reflect.DeepEqual(refusal.Hold, want) {
			t.Errorf("hold = %+v, want %+v", refusal.Hold, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
