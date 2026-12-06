package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestTaskSlotVerificationRefusesAMissingTaskSetterOrUTCTime(t *testing.T) {
	setAt := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	valid := domain.TaskSlotVerification{TaskID: "task-1", SetBy: "cli:operator", SetAt: setAt}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate of a whole setting = %v, want nil", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*domain.TaskSlotVerification)
		want error
	}{
		{"no task", func(s *domain.TaskSlotVerification) { s.TaskID = "" }, domain.ErrEmptyID},
		{"no setter", func(s *domain.TaskSlotVerification) { s.SetBy = "" }, domain.ErrEmptyField},
		{"no time", func(s *domain.TaskSlotVerification) { s.SetAt = time.Time{} }, domain.ErrMissingTimestamp},
		{"non-UTC time", func(s *domain.TaskSlotVerification) {
			s.SetAt = setAt.In(time.FixedZone("UTC+2", 2*60*60))
		}, domain.ErrTimestampNotUTC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := valid
			tc.edit(&s)
			if err := s.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}
