package domain

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const (
	PolicyFollowUpFilingLabels    = "follow_up_filing.labels"
	PolicyFollowUpFilingMilestone = "follow_up_filing.milestone"

	MaxFollowUpFilingTitleBytes     = 256
	MaxFollowUpFilingBodyBytes      = 16 << 10
	MaxFollowUpFilingLabels         = 32
	MaxFollowUpFilingLabelBytes     = 50
	MaxFollowUpFilingMilestoneBytes = 255

	MaxFollowUpFilingObjectiveBytes         = 2 << 10
	MaxFollowUpFilingNonGoalsBytes          = 1 << 10
	MaxFollowUpFilingAffectedContractsBytes = 1 << 10
	MaxFollowUpFilingAcceptanceBytes        = 2 << 10
	MaxFollowUpFilingScopeBytes             = 1 << 10
	MaxFollowUpFilingOriginBytes            = 6 << 10
)

type FollowUpFilingRepository struct {
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repository_id"`
}

func (r FollowUpFilingRepository) Validate() error {
	if !projectRepositoryPattern.MatchString(r.Repo) || strings.Contains(r.Repo, "..") {
		return fmt.Errorf("follow-up filing repo %q: %w", r.Repo, ErrEffectProposalInconsistent)
	}
	if r.RepositoryID <= 0 {
		return fmt.Errorf("follow-up filing repository_id %d: %w", r.RepositoryID, ErrNonPositive)
	}
	return nil
}

type ScreenedIssueText struct {
	Text    string           `json:"text"`
	Ruleset IssueTextRuleset `json:"ruleset"`
	Verdict ScreeningVerdict `json:"verdict"`
}

func (t ScreenedIssueText) validate(field string, maxBytes int, singleLine bool) error {
	if !utf8.ValidString(t.Text) || strings.TrimSpace(t.Text) == "" {
		return fmt.Errorf("follow-up filing %s text: %w", field, ErrEffectProposalInconsistent)
	}
	if len(t.Text) > maxBytes {
		return fmt.Errorf("follow-up filing %s text: %w", field, ErrProposalParameterTooLarge)
	}
	if singleLine && strings.ContainsAny(t.Text, "\r\n") {
		return fmt.Errorf("follow-up filing %s spans lines: %w", field, ErrEffectProposalInconsistent)
	}
	if !t.Ruleset.valid() {
		return fmt.Errorf("follow-up filing %s ruleset %q: %w", field, t.Ruleset, ErrFollowUpFilingTextUnscreened)
	}
	if t.Verdict != ScreeningVerdictPassed {
		return fmt.Errorf("follow-up filing %s verdict %q: %w", field, t.Verdict, ErrFollowUpFilingTextUnscreened)
	}
	return nil
}

type FollowUpFilingSource struct {
	FindingID          FindingID          `json:"finding_id"`
	AdjudicationDigest Digest             `json:"adjudication_digest"`
	Kind               FollowUpSourceKind `json:"kind"`
}

func (s FollowUpFilingSource) Validate() error {
	if s.FindingID == "" {
		return fmt.Errorf("follow-up filing source finding_id: %w", ErrEmptyID)
	}
	if !contentaddr.Valid(string(s.AdjudicationDigest)) {
		return fmt.Errorf("follow-up filing source adjudication_digest %q: %w",
			s.AdjudicationDigest, ErrEffectProposalInconsistent)
	}
	if !s.Kind.valid() {
		return fmt.Errorf("follow-up filing source kind %q: %w", s.Kind, ErrEffectProposalInconsistent)
	}
	return nil
}

type FollowUpFilingParameters struct {
	SubjectHandle OpaqueSubjectHandle      `json:"subject_handle"`
	Repository    FollowUpFilingRepository `json:"repository"`
	Labels        []string                 `json:"labels"`
	Milestone     *string                  `json:"milestone"`
	Title         ScreenedIssueText        `json:"title"`
	Body          ScreenedIssueText        `json:"body"`
	Source        FollowUpFilingSource     `json:"source"`
	Kind          FollowUpFilingKind       `json:"kind,omitempty"`
}

func (p FollowUpFilingParameters) Validate() error {
	if p.SubjectHandle == "" {
		return fmt.Errorf("follow-up filing subject_handle: %w", ErrEmptyID)
	}
	if err := p.Repository.Validate(); err != nil {
		return err
	}
	if p.Labels == nil {
		return fmt.Errorf("follow-up filing labels absent: %w", ErrEffectProposalInconsistent)
	}
	if err := validateFollowUpFilingLabels(p.Labels); err != nil {
		return fmt.Errorf("follow-up filing labels: %w", err)
	}
	if p.Milestone != nil {
		if err := validateFollowUpFilingName(*p.Milestone, MaxFollowUpFilingMilestoneBytes); err != nil {
			return fmt.Errorf("follow-up filing milestone: %w", err)
		}
	}
	if err := p.Title.validate("title", MaxFollowUpFilingTitleBytes, true); err != nil {
		return err
	}
	if err := p.Body.validate("body", MaxFollowUpFilingBodyBytes, false); err != nil {
		return err
	}
	if p.Kind != "" && !p.Kind.valid() {
		return fmt.Errorf("follow-up filing kind %q: %w", p.Kind, ErrEffectProposalInconsistent)
	}
	return p.Source.Validate()
}

func validateFollowUpFilingName(name string, maxBytes int) error {
	if name == "" || strings.TrimSpace(name) != name || !utf8.ValidString(name) {
		return ErrEffectProposalInconsistent
	}
	if len(name) > maxBytes {
		return ErrProposalParameterTooLarge
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return ErrEffectProposalInconsistent
	}
	return nil
}

func validateFollowUpFilingLabels(labels []string) error {
	if len(labels) > MaxFollowUpFilingLabels {
		return ErrProposalParameterTooLarge
	}
	for i, label := range labels {
		if err := validateFollowUpFilingName(label, MaxFollowUpFilingLabelBytes); err != nil {
			return err
		}
		if strings.Contains(label, ",") || (i > 0 && labels[i-1] >= label) {
			return ErrEffectProposalInconsistent
		}
	}
	return nil
}

type FollowUpFilingTarget struct {
	Repo         string
	RepositoryID int64
	Labels       []string
	Milestone    string
}

func (t FollowUpFilingTarget) Validate() error {
	repository := FollowUpFilingRepository{Repo: t.Repo, RepositoryID: t.RepositoryID}
	if err := repository.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrFollowUpFilingTargetInconsistent, err)
	}
	if err := validateFollowUpFilingLabels(t.Labels); err != nil {
		return fmt.Errorf("follow-up filing target labels: %w: %w", ErrFollowUpFilingTargetInconsistent, err)
	}
	if t.Milestone != "" {
		if err := validateFollowUpFilingName(t.Milestone, MaxFollowUpFilingMilestoneBytes); err != nil {
			return fmt.Errorf("follow-up filing target milestone: %w: %w", ErrFollowUpFilingTargetInconsistent, err)
		}
	}
	return nil
}

func DeriveFollowUpFilingTarget(project Project, policy ResolvedPolicy) (FollowUpFilingTarget, error) {
	if err := project.Validate(); err != nil {
		return FollowUpFilingTarget{}, fmt.Errorf("follow-up filing target: %w", err)
	}
	target := FollowUpFilingTarget{Repo: project.Repo, RepositoryID: project.RepositoryID}
	for _, key := range policy.Keys {
		switch key.Key {
		case PolicyFollowUpFilingLabels:
			for _, part := range strings.Split(key.Value, ",") {
				label := strings.TrimSpace(part)
				if label == "" {
					return FollowUpFilingTarget{}, fmt.Errorf("policy %s contains an empty entry: %w",
						PolicyFollowUpFilingLabels, ErrFollowUpFilingPolicyInvalid)
				}
				target.Labels = append(target.Labels, label)
			}
			slices.Sort(target.Labels)
			target.Labels = slices.Compact(target.Labels)
			if err := validateFollowUpFilingLabels(target.Labels); err != nil {
				return FollowUpFilingTarget{}, fmt.Errorf("policy %s: %w: %w",
					PolicyFollowUpFilingLabels, ErrFollowUpFilingPolicyInvalid, err)
			}
		case PolicyFollowUpFilingMilestone:
			milestone := strings.TrimSpace(key.Value)
			if err := validateFollowUpFilingName(milestone, MaxFollowUpFilingMilestoneBytes); err != nil {
				return FollowUpFilingTarget{}, fmt.Errorf("policy %s: %w: %w",
					PolicyFollowUpFilingMilestone, ErrFollowUpFilingPolicyInvalid, err)
			}
			target.Milestone = milestone
		}
	}
	return target, nil
}

type FollowUpFilingInput struct {
	SubjectHandle OpaqueSubjectHandle
	Target        FollowUpFilingTarget
	Source        FollowUpFilingSource
	Title         ScreenedIssueText
	Body          ScreenedIssueText
	Kind          FollowUpFilingKind
}

func followUpFilingLabels(target FollowUpFilingTarget, kind FollowUpFilingKind) []string {
	labels := append([]string{}, target.Labels...)
	if label := kind.Label(); label != "" {
		labels = append(labels, label)
		slices.Sort(labels)
		labels = slices.Compact(labels)
	}
	return labels
}

func (in FollowUpFilingInput) parameters() (FollowUpFilingParameters, error) {
	if err := in.Target.Validate(); err != nil {
		return FollowUpFilingParameters{}, err
	}
	params := FollowUpFilingParameters{
		SubjectHandle: in.SubjectHandle,
		Repository:    FollowUpFilingRepository{Repo: in.Target.Repo, RepositoryID: in.Target.RepositoryID},
		Labels:        followUpFilingLabels(in.Target, in.Kind),
		Title:         in.Title, Body: in.Body, Source: in.Source, Kind: in.Kind,
	}
	if in.Target.Milestone != "" {
		milestone := in.Target.Milestone
		params.Milestone = &milestone
	}
	if err := params.Validate(); err != nil {
		return FollowUpFilingParameters{}, err
	}
	return params, nil
}

func GateFollowUpFiling(proposal EffectProposal, target FollowUpFilingTarget) error {
	if proposal.Kind != EffectFollowUpFiling || proposal.FilingProposal == nil {
		return ErrEffectProposalInconsistent
	}
	filing := proposal.FilingProposal
	if err := filing.Validate(); err != nil {
		return err
	}
	if err := target.Validate(); err != nil {
		return err
	}
	if filing.Repository.RepositoryID != target.RepositoryID {
		return fmt.Errorf("follow-up filing repository: %w", ErrFollowUpFilingTargetMismatch)
	}
	if !slices.Equal(filing.Labels, followUpFilingLabels(target, filing.Kind)) {
		return fmt.Errorf("follow-up filing labels: %w", ErrFollowUpFilingTargetMismatch)
	}
	milestone := ""
	if filing.Milestone != nil {
		milestone = *filing.Milestone
	}
	if milestone != target.Milestone {
		return fmt.Errorf("follow-up filing milestone: %w", ErrFollowUpFilingTargetMismatch)
	}
	return nil
}
