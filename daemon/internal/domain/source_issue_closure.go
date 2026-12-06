package domain

import "fmt"

type SourceIssueClosureParameters struct {
	SubjectHandle OpaqueSubjectHandle `json:"subject_handle"`
	Target        IssueSubjectRef     `json:"target"`
	Resolves      bool                `json:"resolves"`
	Provenance    ClosureProvenance   `json:"provenance"`
	Origin        ClosureFlagOrigin   `json:"origin"`
}

func (p SourceIssueClosureParameters) Validate() error {
	if p.SubjectHandle == "" {
		return fmt.Errorf("source issue closure subject_handle: %w", ErrEmptyID)
	}
	if err := p.Target.Validate(); err != nil {
		return fmt.Errorf("source issue closure target: %w", err)
	}
	if !p.Provenance.valid() {
		return fmt.Errorf("source issue closure provenance %q: %w", p.Provenance, ErrEffectProposalInconsistent)
	}
	if !p.Origin.valid() {
		return fmt.Errorf("source issue closure origin %q: %w", p.Origin, ErrEffectProposalInconsistent)
	}
	if p.Origin == ClosureFlagOriginDaemonFallback && p.Resolves {
		return fmt.Errorf("daemon_fallback closure with resolves set: %w", ErrEffectProposalInconsistent)
	}
	if p.Origin == ClosureFlagOriginPolicyDefault && !p.Resolves {
		return fmt.Errorf("policy_default closure without resolves: %w", ErrEffectProposalInconsistent)
	}
	return nil
}

type ClosableSource struct {
	Present      bool
	Provenance   ClosureProvenance
	Repo         string
	RepositoryID int64
	IssueNumber  int
}

func (c ClosableSource) Validate() error {
	if !c.Present {
		if c.Provenance != "" || c.Repo != "" || c.RepositoryID != 0 || c.IssueNumber != 0 {
			return fmt.Errorf("absent closable source carries fields: %w", ErrClosableSourceInconsistent)
		}
		return nil
	}
	if !c.Provenance.valid() {
		return fmt.Errorf("closable source provenance %q: %w", c.Provenance, ErrClosableSourceInconsistent)
	}
	if c.Repo == "" {
		return fmt.Errorf("closable source repo: %w", ErrClosableSourceInconsistent)
	}
	if c.RepositoryID <= 0 {
		return fmt.Errorf("closable source repository_id %d: %w", c.RepositoryID, ErrClosableSourceInconsistent)
	}
	switch c.Provenance {
	case ClosureProvenanceVerified:
		if c.IssueNumber <= 0 {
			return fmt.Errorf("verified closable source issue_number %d: %w", c.IssueNumber, ErrClosableSourceInconsistent)
		}
	case ClosureProvenanceRecommended:
		if c.IssueNumber != 0 {
			return fmt.Errorf("recommended closable source carries issue_number %d: %w", c.IssueNumber, ErrClosableSourceInconsistent)
		}
	}
	return nil
}

type SourceIssueClosureInput struct {
	SubjectHandle  OpaqueSubjectHandle
	Source         ClosableSource
	ProposedTarget IssueSubjectRef
	Origin         ClosureFlagOrigin
	Resolves       bool
}

func (in SourceIssueClosureInput) parameters() (SourceIssueClosureParameters, error) {
	if in.SubjectHandle == "" {
		return SourceIssueClosureParameters{}, fmt.Errorf("source issue closure subject_handle: %w", ErrEmptyID)
	}
	if !in.Origin.valid() {
		return SourceIssueClosureParameters{}, fmt.Errorf("source issue closure origin %q: %w", in.Origin, ErrEffectProposalInconsistent)
	}
	if err := in.Source.Validate(); err != nil {
		return SourceIssueClosureParameters{}, err
	}
	if !in.Source.Present {
		return SourceIssueClosureParameters{}, ErrClosableSourceAbsent
	}
	target, err := in.closureTarget()
	if err != nil {
		return SourceIssueClosureParameters{}, err
	}
	resolves := in.Resolves
	switch in.Origin {
	case ClosureFlagOriginDaemonFallback:
		resolves = false
	case ClosureFlagOriginPolicyDefault:
		resolves = true
	case ClosureFlagOriginProposeSite:
	}
	params := SourceIssueClosureParameters{
		SubjectHandle: in.SubjectHandle, Target: target, Resolves: resolves,
		Provenance: in.Source.Provenance, Origin: in.Origin,
	}
	if err := params.Validate(); err != nil {
		return SourceIssueClosureParameters{}, err
	}
	return params, nil
}

func (in SourceIssueClosureInput) closureTarget() (IssueSubjectRef, error) {
	switch in.Source.Provenance {
	case ClosureProvenanceVerified:
		return IssueSubjectRef{
			Repo: in.Source.Repo, RepositoryID: in.Source.RepositoryID, IssueNumber: in.Source.IssueNumber,
		}, nil
	case ClosureProvenanceRecommended:
		target := in.ProposedTarget
		if err := target.Validate(); err != nil {
			return IssueSubjectRef{}, fmt.Errorf("recommended closure target: %w", err)
		}
		if target.RepositoryID != in.Source.RepositoryID {
			return IssueSubjectRef{}, fmt.Errorf("recommended closure target %q/%d outside source repository: %w",
				target.Repo, target.RepositoryID, ErrClosureTargetMismatch)
		}
		return target, nil
	}
	return IssueSubjectRef{}, ErrClosableSourceInconsistent
}

func GateSourceIssueClosure(proposal EffectProposal, closable ClosableSource) error {
	if proposal.Kind != EffectSourceIssueClosure || proposal.ClosureProposal == nil {
		return ErrEffectProposalInconsistent
	}
	if err := proposal.ClosureProposal.Validate(); err != nil {
		return err
	}
	if err := closable.Validate(); err != nil {
		return err
	}
	if !closable.Present {
		return ErrClosableSourceAbsent
	}
	c := proposal.ClosureProposal
	if c.Provenance != closable.Provenance {
		return ErrClosureProvenanceMismatch
	}
	switch closable.Provenance {
	case ClosureProvenanceVerified:
		if c.Target.RepositoryID != closable.RepositoryID || c.Target.IssueNumber != closable.IssueNumber {
			return ErrClosureTargetMismatch
		}
		return nil
	case ClosureProvenanceRecommended:
		if c.Target.RepositoryID != closable.RepositoryID {
			return ErrClosureTargetMismatch
		}
		return nil
	}
	return ErrClosableSourceInconsistent
}
