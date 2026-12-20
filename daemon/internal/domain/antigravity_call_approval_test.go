package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func callApproval() domain.AntigravityCallApproval {
	return domain.AntigravityCallApproval{
		EnrollmentID: "enroll-1", Generation: 1,
		Kinds:      []domain.AntigravityCallKind{domain.AntigravityCallReview, domain.AntigravityCallModelList},
		ApprovedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func TestAntigravityCallApprovalValidate(t *testing.T) {
	if err := callApproval().Validate(); err != nil {
		t.Fatalf("valid approval: %v", err)
	}
	withdrawn := callApproval()
	at := withdrawn.ApprovedAt.Add(time.Hour)
	withdrawn.WithdrawnAt = &at
	if err := withdrawn.Validate(); err != nil {
		t.Fatalf("withdrawn approval: %v", err)
	}

	cases := map[string]struct {
		mutate func(*domain.AntigravityCallApproval)
		want   error
	}{
		"no enrollment":   {func(a *domain.AntigravityCallApproval) { a.EnrollmentID = "" }, domain.ErrEmptyID},
		"generation zero": {func(a *domain.AntigravityCallApproval) { a.Generation = 0 }, domain.ErrNonPositive},
		"no kind": {
			func(a *domain.AntigravityCallApproval) { a.Kinds = nil }, domain.ErrAntigravityCallApprovalInvalid,
		},
		"unknown kind": {func(a *domain.AntigravityCallApproval) {
			a.Kinds = append(a.Kinds, "shell")
		}, domain.ErrAntigravityCallKindUnknown},
		"repeated kind": {func(a *domain.AntigravityCallApproval) {
			a.Kinds = append(a.Kinds, domain.AntigravityCallReview)
		}, domain.ErrAntigravityCallApprovalInvalid},
		"approved_at zero": {
			func(a *domain.AntigravityCallApproval) { a.ApprovedAt = time.Time{} }, domain.ErrMissingTimestamp,
		},
		"approved_at not UTC": {func(a *domain.AntigravityCallApproval) {
			a.ApprovedAt = a.ApprovedAt.In(time.FixedZone("x", 3600))
		}, domain.ErrTimestampNotUTC},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			a := callApproval()
			tc.mutate(&a)
			if err := a.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAntigravityCallApprovalCovers(t *testing.T) {
	a := callApproval()
	covered := map[domain.AntigravityCallKind]bool{
		domain.AntigravityCallReview: true, domain.AntigravityCallModelList: true,
	}
	for _, kind := range domain.AllAntigravityCallKinds {
		if got := a.Covers(kind); got != covered[kind] {
			t.Fatalf("Covers(%q) = %v, want %v", kind, got, covered[kind])
		}
	}
	if a.Covers("shell") {
		t.Fatal("an approval covers a kind outside the enum")
	}
	at := a.ApprovedAt.Add(time.Hour)
	a.WithdrawnAt = &at
	if a.Covers(domain.AntigravityCallReview) {
		t.Fatal("a withdrawn approval still covers a kind it names")
	}
}

func TestAntigravityWriterApprovalIsSeparate(t *testing.T) {
	older := []domain.AntigravityCallKind{"review", "model_list", "usage_reading", "proof_launch"}
	a := callApproval()
	a.Kinds = older
	if a.Covers(domain.AntigravityCallWriter) {
		t.Fatal("an approval of the four older kinds covers a writer")
	}
	a.Kinds = []domain.AntigravityCallKind{domain.AntigravityCallWriter}
	if err := a.Validate(); err != nil || !a.Covers(domain.AntigravityCallWriter) {
		t.Fatalf("a writer approval: Validate() = %v, Covers(writer) = %v", err, a.Covers(domain.AntigravityCallWriter))
	}
	for _, kind := range older {
		if a.Covers(kind) {
			t.Fatalf("a writer approval covers %q", kind)
		}
	}
}

func TestParseAntigravityCallKind(t *testing.T) {
	for _, kind := range domain.AllAntigravityCallKinds {
		got, err := domain.ParseAntigravityCallKind(string(kind))
		if err != nil || got != kind {
			t.Fatalf("ParseAntigravityCallKind(%q) = %q, %v", kind, got, err)
		}
	}
	for _, bad := range []string{"", "shell", "Writer", "Review", " review"} {
		if _, err := domain.ParseAntigravityCallKind(bad); !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("ParseAntigravityCallKind(%q) = %v, want ErrAntigravityCallKindUnknown", bad, err)
		}
	}
}

func TestValidateAntigravityCallKindsAcceptsNone(t *testing.T) {
	if err := domain.ValidateAntigravityCallKinds(nil); err != nil {
		t.Fatalf("ValidateAntigravityCallKinds(nil) = %v", err)
	}
}

func TestAntigravityCallApprovalWithdrawalIsNotOrderedAgainstApproval(t *testing.T) {
	a := callApproval()
	before := a.ApprovedAt.Add(-time.Hour)
	a.WithdrawnAt = &before
	if err := a.Validate(); err != nil {
		t.Fatalf("withdrawal stamped before approval: %v", err)
	}
	local := a.ApprovedAt.Add(time.Hour).In(time.FixedZone("PDT", -7*3600))
	a.WithdrawnAt = &local
	if err := a.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("non-UTC withdrawn_at: Validate() = %v, want ErrTimestampNotUTC", err)
	}
}
