package credential

import (
	"errors"
	"math"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestCodexEnrollmentFailureClassMapsEveryRegisteredValue(t *testing.T) {
	t.Parallel()
	for _, class := range AllCodexAuthEnrollmentFailures {
		if _, err := codexEnrollmentFailureClass(class); err != nil {
			t.Fatalf("registered failure class %q is unmapped: %v", class, err)
		}
	}
	if _, err := codexEnrollmentFailureClass("unknown"); err == nil {
		t.Fatal("unknown enrollment failure class mapped")
	}
}

func TestCodexAuthReenrollmentOccurrencesRequireCanonicalNumericOrder(t *testing.T) {
	t.Parallel()
	id := domain.AuthIdentityID("codex-order")
	prefix := store.CodexReenrollmentMarkerPrefix(id)
	item := func(occurrence int) domain.AttentionItem {
		got, err := codexAuthReenrollmentItem(
			id, occurrence, "project-1", 1, domain.StatusOpen, nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, suffix := range []string{"+1", "01", " 1", "0", "-1", "999999999999999999999999999999999999"} {
		malformed := item(1)
		malformed.ID = domain.ItemID(prefix + suffix)
		if _, err := validateCodexAuthReenrollmentItem(malformed, id); !errors.Is(err, domain.ErrCodexReenrollmentMarkerMismatch) {
			t.Errorf("occurrence suffix %q accepted", suffix)
		}
	}
	items := []store.Snapshotted[domain.AttentionItem]{
		{Value: item(10)},
		{Value: item(2)},
	}
	occurrences, err := scanCodexAuthReenrollmentOccurrences(items, id)
	if err != nil {
		t.Fatal(err)
	}
	if occurrences.latestOccurrence != 10 || occurrences.latest.ID != domain.ItemID(prefix+"10") {
		t.Fatalf("latest occurrence = %d, %q", occurrences.latestOccurrence, occurrences.latest.ID)
	}
	if _, err := store.NextCodexReenrollmentMarkerOccurrence(math.MaxInt); !errors.Is(err, domain.ErrCodexReenrollmentMarkerMismatch) {
		t.Fatalf("exhausted occurrence = %v, want marker mismatch", err)
	}
}
