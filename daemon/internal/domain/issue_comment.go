package domain

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type IssueCommentSource struct {
	FindingID          FindingID `json:"finding_id"`
	AdjudicationDigest Digest    `json:"adjudication_digest"`
	SearchDigest       Digest    `json:"search_digest"`
}

func (s IssueCommentSource) Validate() error {
	if s.FindingID == "" {
		return fmt.Errorf("issue comment source finding_id: %w", ErrEmptyID)
	}
	if !contentaddr.Valid(string(s.AdjudicationDigest)) {
		return fmt.Errorf("issue comment source adjudication_digest %q: %w",
			s.AdjudicationDigest, ErrEffectProposalInconsistent)
	}
	if !contentaddr.Valid(string(s.SearchDigest)) {
		return fmt.Errorf("issue comment source search_digest %q: %w",
			s.SearchDigest, ErrEffectProposalInconsistent)
	}
	return nil
}

type IssueCommentParameters struct {
	SubjectHandle OpaqueSubjectHandle      `json:"subject_handle"`
	Repository    FollowUpFilingRepository `json:"repository"`
	IssueNumber   int                      `json:"issue_number"`
	Body          ScreenedIssueText        `json:"body"`
	Source        IssueCommentSource       `json:"source"`
}

func (p IssueCommentParameters) Validate() error {
	if p.SubjectHandle == "" {
		return fmt.Errorf("issue comment subject_handle: %w", ErrEmptyID)
	}
	if err := p.Repository.Validate(); err != nil {
		return err
	}
	if p.IssueNumber <= 0 {
		return fmt.Errorf("issue comment issue_number %d: %w", p.IssueNumber, ErrNonPositive)
	}
	if err := p.Body.validate("comment body", MaxFollowUpFilingBodyBytes, false); err != nil {
		return err
	}
	return p.Source.Validate()
}

type IssueCommentInput struct {
	SubjectHandle OpaqueSubjectHandle
	Repository    FollowUpFilingRepository
	Search        DuplicateSearch
	Body          ScreenedIssueText
}

func (in IssueCommentInput) parameters() (IssueCommentParameters, error) {
	if err := in.Repository.Validate(); err != nil {
		return IssueCommentParameters{}, err
	}
	if err := in.Search.Validate(); err != nil {
		return IssueCommentParameters{}, err
	}
	if in.Search.Repository.RepositoryID != in.Repository.RepositoryID {
		return IssueCommentParameters{}, fmt.Errorf("issue comment search repository: %w", ErrIssueCommentTargetMismatch)
	}
	issue, ok := in.Search.DuplicateIssue()
	if !ok {
		return IssueCommentParameters{}, ErrIssueCommentNotDuplicate
	}
	params := IssueCommentParameters{
		SubjectHandle: in.SubjectHandle, Repository: in.Repository, IssueNumber: issue, Body: in.Body,
		Source: IssueCommentSource{
			FindingID: in.Search.FindingID, AdjudicationDigest: in.Search.AdjudicationDigest,
			SearchDigest: in.Search.Digest,
		},
	}
	if err := params.Validate(); err != nil {
		return IssueCommentParameters{}, err
	}
	return params, nil
}

func GateIssueComment(proposal EffectProposal, repository FollowUpFilingRepository, search DuplicateSearch) error {
	if proposal.Kind != EffectIssueComment || proposal.CommentProposal == nil {
		return ErrEffectProposalInconsistent
	}
	comment := proposal.CommentProposal
	if err := comment.Validate(); err != nil {
		return err
	}
	if err := repository.Validate(); err != nil {
		return err
	}
	if comment.Repository.RepositoryID != repository.RepositoryID {
		return fmt.Errorf("issue comment repository: %w", ErrIssueCommentTargetMismatch)
	}
	if err := search.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrIssueCommentSourceMismatch, err)
	}
	if search.Digest != comment.Source.SearchDigest || search.FindingID != comment.Source.FindingID ||
		search.AdjudicationDigest != comment.Source.AdjudicationDigest {
		return fmt.Errorf("issue comment source names another search: %w", ErrIssueCommentSourceMismatch)
	}
	if search.Repository.RepositoryID != comment.Repository.RepositoryID {
		return fmt.Errorf("issue comment search repository: %w", ErrIssueCommentTargetMismatch)
	}
	issue, ok := search.DuplicateIssue()
	if !ok {
		return ErrIssueCommentNotDuplicate
	}
	if issue != comment.IssueNumber {
		return fmt.Errorf("issue comment issue %d, search names %d: %w",
			comment.IssueNumber, issue, ErrIssueCommentTargetMismatch)
	}
	return nil
}

func EffectGateOn(policy ResolvedPolicy, key WorkflowPolicyKey) bool {
	for _, k := range policy.Keys {
		if k.Key == string(key) {
			return k.Value != "false"
		}
	}
	return false
}
