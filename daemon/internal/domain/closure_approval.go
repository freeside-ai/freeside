package domain

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type ProspectiveMerge struct {
	PublicationIdentity Digest `json:"publication_identity"`
	CandidateHeadSHA    string `json:"candidate_head_sha"`
	BaseRef             string `json:"base_ref"`
	BaseSHA             string `json:"base_sha"`
}

func (m ProspectiveMerge) Validate() error {
	if !contentaddr.Valid(string(m.PublicationIdentity)) {
		return fmt.Errorf("prospective merge publication_identity %q: %w", m.PublicationIdentity, ErrClosureApprovalInconsistent)
	}
	for name, v := range map[string]string{
		"candidate_head_sha": m.CandidateHeadSHA, "base_ref": m.BaseRef, "base_sha": m.BaseSHA,
	} {
		if v == "" {
			return fmt.Errorf("prospective merge %s: %w", name, ErrClosureApprovalInconsistent)
		}
	}
	return nil
}

type ClosureApproval struct {
	ProposalDigest      Digest               `json:"proposal_digest"`
	PublicationIdentity Digest               `json:"publication_identity"`
	CandidateHeadSHA    string               `json:"candidate_head_sha"`
	BaseRef             string               `json:"base_ref"`
	BaseSHA             string               `json:"base_sha"`
	Actor               ClosureApprovalActor `json:"actor"`
}

func (a ClosureApproval) Validate() error {
	if !contentaddr.Valid(string(a.ProposalDigest)) {
		return fmt.Errorf("closure approval proposal_digest %q: %w", a.ProposalDigest, ErrClosureApprovalInconsistent)
	}
	if !contentaddr.Valid(string(a.PublicationIdentity)) {
		return fmt.Errorf("closure approval publication_identity %q: %w", a.PublicationIdentity, ErrClosureApprovalInconsistent)
	}
	for name, v := range map[string]string{
		"candidate_head_sha": a.CandidateHeadSHA, "base_ref": a.BaseRef, "base_sha": a.BaseSHA,
	} {
		if v == "" {
			return fmt.Errorf("closure approval %s: %w", name, ErrClosureApprovalInconsistent)
		}
	}
	if !a.Actor.valid() {
		return fmt.Errorf("closure approval actor %q: %w", a.Actor, ErrClosureApprovalInconsistent)
	}
	return nil
}

func (a ClosureApproval) AuthorizesClose(proposal EffectProposal, merge ProspectiveMerge) bool {
	if a.Validate() != nil || merge.Validate() != nil || proposal.Validate() != nil {
		return false
	}
	if proposal.Kind != EffectSourceIssueClosure || proposal.ClosureProposal == nil || !proposal.ClosureProposal.Resolves {
		return false
	}
	return a.ProposalDigest == proposal.Digest &&
		a.PublicationIdentity == merge.PublicationIdentity &&
		a.CandidateHeadSHA == merge.CandidateHeadSHA &&
		a.BaseRef == merge.BaseRef &&
		a.BaseSHA == merge.BaseSHA
}
