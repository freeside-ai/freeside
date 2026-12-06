package domain_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestNewExportRejectionDetachesTheCallersFindings(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	in := validExportRejectionInput(a)
	want := in.Findings[0]
	r, err := domain.NewExportRejection(in)
	if err != nil {
		t.Fatalf("NewExportRejection: %v", err)
	}
	in.Findings[0].Kind = "edited after construction"
	if r.Findings[0] != want {
		t.Fatalf("record finding = %+v after the caller edited its slice, want %+v", r.Findings[0], want)
	}
}
