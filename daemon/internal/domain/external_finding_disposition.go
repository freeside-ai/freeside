package domain

import (
	"fmt"
	"time"
)

type ExternalFindingDisposition struct {
	FindingID               FindingID         `json:"finding_id"`
	RunID                   RunID             `json:"run_id"`
	Round                   int               `json:"round"`
	Disposition             ReviewDisposition `json:"disposition"`
	Reason                  string            `json:"reason"`
	AdjudicationDigest      *Digest           `json:"adjudication_digest"`
	RemediationInvocationID *InvocationID     `json:"remediation_invocation_id"`
	CreatedAt               time.Time         `json:"created_at"`
}

func (d ExternalFindingDisposition) Adjudication() Digest {
	if d.AdjudicationDigest == nil {
		return ""
	}
	return *d.AdjudicationDigest
}

func (d ExternalFindingDisposition) Remediation() InvocationID {
	if d.RemediationInvocationID == nil {
		return ""
	}
	return *d.RemediationInvocationID
}

func (d ExternalFindingDisposition) Validate() error {
	if (d.AdjudicationDigest != nil && *d.AdjudicationDigest == "") ||
		(d.RemediationInvocationID != nil && *d.RemediationInvocationID == "") {
		return fmt.Errorf("external finding disposition binding set but empty: %w", ErrEmptyField)
	}
	record := ReviewDispositionRecord{
		d.FindingID, d.RunID, d.Round, d.Disposition, d.Reason,
		d.Adjudication(), d.Remediation(), d.CreatedAt,
	}
	if err := record.Validate(); err != nil {
		return fmt.Errorf("external finding disposition: %w", err)
	}
	return nil
}
