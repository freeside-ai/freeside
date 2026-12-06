package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAlternateAgentOfferValidateRefusesEachMissingOrMalformedFact(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mutate func(*domain.AlternateAgentOffer)
		want   error
	}{
		"an enrollment a launch cannot pass": {func(o *domain.AlternateAgentOffer) { o.Enrollment = "-x" }, domain.ErrEmptyID},
		"an invalid agent name": {func(o *domain.AlternateAgentOffer) {
			o.Enrollment, o.Agent = "", "Claude A"
		}, domain.ErrInvalidAgentName},
		"an unknown harness": {func(o *domain.AlternateAgentOffer) { o.Harness = "vim" }, domain.ErrInvalidHarnessClientKind},
		"a blank model":      {func(o *domain.AlternateAgentOffer) { o.Model = "  " }, domain.ErrEmptyField},
	} {
		offer := testOffer("a")
		tc.mutate(&offer)
		if err := offer.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate = %v, want %v", name, err, tc.want)
		}
	}
}

func TestAlternateAgentChoiceRefusalNamesTheFieldNotItsText(t *testing.T) {
	t.Parallel()
	for field, choice := range map[string]domain.AlternateAgentChoice{
		"enrollment_id": {EnrollmentID: "-secret-enrollment"},
		"model_id":      {EnrollmentID: "claude-b/claude_code", ModelID: "secret model"},
		"effort":        {EnrollmentID: "claude-b/claude_code", Effort: "secret\teffort"},
	} {
		err := choice.Validate()
		if !errors.Is(err, domain.ErrInvalidTaskLineSelection) {
			t.Fatalf("%s: Validate = %v, want ErrInvalidTaskLineSelection", field, err)
		}
		if !strings.Contains(err.Error(), field) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: refusal %q, want the field's name and none of its text", field, err)
		}
	}
}

func TestNewAlternateAgentRetryBuildsOnlyAV2RecordDetachedFromItsInput(t *testing.T) {
	t.Parallel()
	selection := testRetrySelection
	record, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: "task-1", Role: domain.RoleImplementer, FailedInvocationID: "inv-1",
		CommandID: "cmd-1", Selection: &selection, Pool: "pool-b",
		Qualification: domain.AlternateAgentDifferentPool, RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	selection.EnrollmentID = "claude-c/claude_code"
	if err := record.Validate(); err != nil {
		t.Fatalf("editing the input's selection changed the record: %v", err)
	}
	v1 := record
	v1.Selection, v1.Agent = nil, "claude-b"
	if _, err := domain.NewAlternateAgentRetry(v1); !errors.Is(err, domain.ErrInvalidTaskLineSelection) {
		t.Fatalf("a v1 record: NewAlternateAgentRetry = %v, want ErrInvalidTaskLineSelection", err)
	}
}

func TestAlternateAgentRetryValidateRefusesANonUTCRecordedAt(t *testing.T) {
	t.Parallel()
	record := testRetry(t)
	record.RecordedAt = record.RecordedAt.In(time.FixedZone("x", 3600))
	var err error
	if record.ID, err = record.ComputeID(); err != nil {
		t.Fatal(err)
	}
	if err := record.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("Validate = %v, want ErrTimestampNotUTC", err)
	}
}
