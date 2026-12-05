package publish

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestValidateExecutionReservationStateRejectsInvalidState(t *testing.T) {
	t.Parallel()
	claim, err := NewReservation("inv-0001", "run-0001")
	if err != nil {
		t.Fatalf("NewReservation: %v", err)
	}

	err = validateExecutionReservationState(
		"", store.QueueEntry{}, claim, "inv-producing",
	)
	if err == nil {
		t.Fatal("invalid invocation state passed the execution reservation gate")
	}
	if want := unhandledInvocationState("").Error(); err.Error() != want {
		t.Fatalf("invalid invocation state error = %q, want %q", err, want)
	}
}

func TestValidateExecutionReservationStateBindsACommittedIntentToItsRunAndSource(t *testing.T) {
	t.Parallel()
	claim, err := NewReservation("inv-0001", "run-0001")
	if err != nil {
		t.Fatal(err)
	}
	committed := func(runID domain.RunID, producing domain.InvocationID) store.QueueEntry {
		t.Helper()
		intent := publicationrecord.Intent{
			FormatVersion: publicationrecord.IntentFormatCurrent,
			Identity:      domain.Digest(contentaddr.Sum([]byte("execution-reservation"))),
			InvocationID:  claim.InvocationID, Repo: "freeside-ai/evidence-repo", BaseRef: "main",
			SourceHeadSHA:         strings.Repeat("a", 40),
			AuthorizationID:       domain.Digest("sha256:" + strings.Repeat("c", 64)),
			ProducingInvocationID: producing, ReservationRunID: runID,
		}
		intent.Branch = Identity{digest: intent.Identity}.BranchName()
		payload, err := intent.Encode()
		if err != nil {
			t.Fatal(err)
		}
		entry := store.QueueEntry{IdempotencyKey: "publication/inv-0001", Payload: payload, PayloadVersion: publicationrecord.IntentFormatCurrent}
		if _, err := DecodeStoredIntent(entry); err != nil {
			t.Fatalf("fixture intent does not decode: %v", err)
		}
		return entry
	}
	if err := validateExecutionReservationState(invocationCommitted, committed(claim.RunID, "inv-producing"), claim, "inv-producing"); err != nil {
		t.Fatalf("matching committed intent refused: %v", err)
	}
	for name, entry := range map[string]store.QueueEntry{
		"another run":                  committed("run-other", "inv-producing"),
		"another producing invocation": committed(claim.RunID, "inv-other"),
	} {
		if err := validateExecutionReservationState(invocationCommitted, entry, claim, "inv-producing"); !errors.Is(err, ErrInvocationReserved) {
			t.Errorf("%s: err = %v, want ErrInvocationReserved", name, err)
		}
	}
}
