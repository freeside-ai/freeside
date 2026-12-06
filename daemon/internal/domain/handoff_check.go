package domain

import (
	"errors"
	"fmt"
)

type HandoffCheck struct {
	RunID           RunID         `json:"run_id"`
	PublicationID   InvocationID  `json:"publication_id"`
	HeadSHA         string        `json:"head_sha"`
	EvidenceBaseSHA string        `json:"evidence_base_sha"`
	TipSHA          string        `json:"tip_sha"`
	WorkflowAuditID int64         `json:"workflow_audit_id"`
	Merge           *HandoffMerge `json:"merge"`
}

type HandoffMerge struct {
	MergeSHA                string `json:"merge_sha"`
	VerificationProofDigest Digest `json:"verification_proof_digest"`
}

var ErrHandoffCheckInconsistent = errors.New("handoff check merge contradicts its tip and evidence base")

func (c HandoffCheck) Validate() error {
	if c.RunID == "" || c.PublicationID == "" || c.HeadSHA == "" ||
		c.EvidenceBaseSHA == "" || c.TipSHA == "" {
		return fmt.Errorf("handoff check: %w", ErrEmptyField)
	}
	if c.Merge == nil {
		return nil
	}
	if !c.Moved() {
		return fmt.Errorf("handoff check names a merge for an unchanged tip: %w", ErrHandoffCheckInconsistent)
	}
	if c.Merge.VerificationProofDigest == "" {
		return fmt.Errorf("handoff check merge proof: %w", ErrEmptyField)
	}
	return c.MergeIdentity().Validate()
}

func (c HandoffCheck) Moved() bool { return c.TipSHA != c.EvidenceBaseSHA }

func (c HandoffCheck) Proved() bool { return !c.Moved() || c.Merge != nil }

func (c HandoffCheck) MergeIdentity() ProspectiveMergeIdentity {
	identity := ProspectiveMergeIdentity{BaseSHA: c.TipSHA, HeadSHA: c.HeadSHA}
	if c.Merge != nil {
		identity.MergeSHA = c.Merge.MergeSHA
	}
	return identity
}
