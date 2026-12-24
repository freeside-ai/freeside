package runnerio

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"
)

func TestCheckValid(t *testing.T) {
	t.Parallel()
	for _, c := range AllChecks {
		if !c.valid() {
			t.Errorf("Check %q: valid() = false, want true", c)
		}
	}
	for _, c := range []Check{"", "credential-separation", "check_6"} {
		if c.valid() {
			t.Errorf("Check %q: valid() = true, want false", c)
		}
	}
}

func TestAllChecksDistinct(t *testing.T) {
	t.Parallel()
	seen := make(map[Check]bool, len(AllChecks))
	for _, c := range AllChecks {
		if seen[c] {
			t.Errorf("check identifier %q listed twice", c)
		}
		seen[c] = true
	}
}

func TestConformanceFailureClassAndDetails(t *testing.T) {
	t.Parallel()
	var err error = &ConformanceFailure{
		Backend: "some_backend",
		Check:   CheckWriterTermination,
		Reason:  "state running after stop deadline",
	}

	if !errors.Is(err, ErrConformance) {
		t.Fatal("errors.Is(err, ErrConformance) = false, want true")
	}
	var cf *ConformanceFailure
	if !errors.As(err, &cf) {
		t.Fatal("errors.As(err, *ConformanceFailure) = false, want true")
	}
	if cf.Check != CheckWriterTermination {
		t.Errorf("Check = %q, want %q", cf.Check, CheckWriterTermination)
	}
	for _, want := range []string{"some_backend", string(CheckWriterTermination), "stop deadline"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Error() = %q, missing %q", err.Error(), want)
		}
	}
}

func TestFailwReachesCauseOnlyThroughErr(t *testing.T) {
	t.Parallel()
	pathErr := &fs.PathError{Op: "open", Path: "/run/ward/x", Err: syscall.EACCES}
	cause := fmt.Errorf("read manifest: %w", pathErr)
	err := Failw(CheckExportVerification, cause, "read manifest: %v", cause)

	if !errors.Is(err, ErrConformance) {
		t.Fatal("errors.Is(err, ErrConformance) = false, want true")
	}
	var cf *ConformanceFailure
	if !errors.As(err, &cf) {
		t.Fatal("errors.As(err, *ConformanceFailure) = false, want true")
	}
	var got *fs.PathError
	if !errors.As(cf.Err, &got) {
		t.Fatal("errors.As(cf.Err, *fs.PathError) = false, want true")
	}
	if got != pathErr {
		t.Errorf("errors.As(cf.Err) reached %v, want %v", got, pathErr)
	}
}

func TestFailwTextMatchesFailf(t *testing.T) {
	t.Parallel()
	cause := errors.New("disk full")
	format, args := "write %s: %v", []any{"journal", cause}
	withCause := Failw(CheckRecovery, cause, format, args...)
	without := Failf(CheckRecovery, format, args...)
	if withCause.Error() != without.Error() {
		t.Errorf("failw Error() = %q, failf Error() = %q, want equal",
			withCause.Error(), without.Error())
	}
	var cf *ConformanceFailure
	if !errors.As(withCause, &cf) || cf.Reason != "write journal: disk full" {
		t.Errorf("failw Reason = %q, want %q", cf.Reason, "write journal: disk full")
	}
}

func TestContentEvidenceIsReachableThroughAWrappedFailure(t *testing.T) {
	t.Parallel()
	for _, evidence := range []bool{true, false} {
		err := fmt.Errorf("recover: %w", &ConformanceFailure{
			Backend: BackendName, Check: CheckExportVerification, Reason: "digest mismatch",
			ContentEvidence: evidence,
		})
		if !errors.Is(err, ErrConformance) || errors.Is(err, ErrContentEvidence) != evidence {
			t.Errorf("content evidence %t: conformance %t, content evidence %t", evidence,
				errors.Is(err, ErrConformance), errors.Is(err, ErrContentEvidence))
		}
	}
}
