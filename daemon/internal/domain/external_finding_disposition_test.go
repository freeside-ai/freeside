package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestExternalFindingDispositionValidate(t *testing.T) {
	t.Parallel()
	adjudicationDigest := domain.Digest("sha256:" + strings.Repeat("a", 64))
	remediation := domain.InvocationID("review-run-1-3")
	fixed := domain.ExternalFindingDisposition{
		FindingID: "finding-1", RunID: "run-1", Round: 2,
		Disposition: domain.ReviewDispositionFixed, Reason: "remediated in round 3",
		RemediationInvocationID: &remediation,
		CreatedAt:               time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC),
	}
	if err := fixed.Validate(); err != nil {
		t.Fatalf("valid fixed disposition rejected: %v", err)
	}
	decided := fixed
	decided.Disposition = domain.ReviewDispositionDeclined
	decided.RemediationInvocationID, decided.AdjudicationDigest = nil, &adjudicationDigest
	if err := decided.Validate(); err != nil {
		t.Fatalf("valid declined disposition rejected: %v", err)
	}
	for name, tc := range map[string]struct {
		mutate func(*domain.ExternalFindingDisposition)
		want   error
	}{
		"disposition": {
			func(d *domain.ExternalFindingDisposition) { d.Disposition = "ignored" }, domain.ErrInvalidReviewDisposition,
		},
		"fixed without remediation": {
			func(d *domain.ExternalFindingDisposition) { d.RemediationInvocationID = nil }, domain.ErrEmptyField,
		},
		"fixed with adjudication": {
			func(d *domain.ExternalFindingDisposition) { d.AdjudicationDigest = &adjudicationDigest },
			domain.ErrInvalidDispositionAdjudication,
		},
		"declined without adjudication": {
			func(d *domain.ExternalFindingDisposition) {
				d.Disposition, d.RemediationInvocationID = domain.ReviewDispositionDeclined, nil
			}, domain.ErrEmptyField,
		},
		"deferred with remediation": {
			func(d *domain.ExternalFindingDisposition) {
				d.Disposition, d.AdjudicationDigest = domain.ReviewDispositionDeferred, &adjudicationDigest
			}, domain.ErrInvalidHeadBinding,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record := fixed
			tc.mutate(&record)
			if err := record.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}
