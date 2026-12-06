package domain

import (
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type ReviewRecord struct {
	InvocationID        InvocationID     `json:"invocation_id"`
	RunID               RunID            `json:"run_id"`
	Round               int              `json:"round"`
	Admission           *ReviewAdmission `json:"admission,omitempty"`
	ConfigurationDigest Digest           `json:"configuration_digest"`
	InstructionDigest   Digest           `json:"instruction_digest"`
	BaseSHA             string           `json:"base_sha"`
	HeadSHA             string           `json:"head_sha"`
	CompletedAt         time.Time        `json:"completed_at"`
	CompletionEvidence  Digest           `json:"completion_evidence"`
	Outcome             ReviewOutcome    `json:"outcome"`
	FindingIDs          []FindingID      `json:"finding_ids"`
}

func (r ReviewRecord) attribution() reviewAttribution {
	return reviewAttribution{
		admission: r.Admission, invocationID: r.InvocationID, runID: r.RunID, role: RoleReviewer,
	}
}

func (r ReviewRecord) Provider() string { return r.attribution().providerLabel() }

func (r ReviewRecord) ModelConfiguration() string { return r.attribution().modelConfigurationLabel() }

func (r ReviewRecord) SharesSegment(other ReviewRecord) bool {
	if r.ConfigurationDigest != other.ConfigurationDigest {
		return false
	}
	return r.Admission.AgentBinding.AgentDigest == other.Admission.AgentBinding.AgentDigest
}

type ReviewDispositionRecord struct {
	FindingID               FindingID         `json:"finding_id"`
	RunID                   RunID             `json:"run_id"`
	Round                   int               `json:"round"`
	Disposition             ReviewDisposition `json:"disposition"`
	Reason                  string            `json:"reason"`
	AdjudicationDigest      Digest            `json:"adjudication_digest,omitempty"`
	RemediationInvocationID InvocationID      `json:"remediation_invocation_id,omitempty"`
	CreatedAt               time.Time         `json:"created_at"`
}

func (r ReviewDispositionRecord) Validate() error {
	switch {
	case r.FindingID == "" || r.RunID == "":
		return fmt.Errorf("review disposition identity: %w", ErrEmptyID)
	case r.Round < 1:
		return fmt.Errorf("review disposition round %d: %w", r.Round, ErrNonPositive)
	case !r.Disposition.valid():
		return fmt.Errorf("review disposition %q: %w", r.Disposition, ErrInvalidReviewDisposition)
	case r.Reason == "":
		return fmt.Errorf("review disposition reason: %w", ErrEmptyField)
	case r.Disposition != ReviewDispositionFixed && r.AdjudicationDigest == "":
		return fmt.Errorf("final review disposition adjudication binding: %w", ErrEmptyField)
	case r.Disposition != ReviewDispositionFixed && !contentaddr.Valid(string(r.AdjudicationDigest)):
		return fmt.Errorf("final review disposition adjudication binding %q: %w",
			r.AdjudicationDigest, ErrInvalidDispositionAdjudication)
	case r.Disposition == ReviewDispositionFixed && r.AdjudicationDigest != "":
		return fmt.Errorf("fixed review disposition adjudication binding: %w", ErrInvalidDispositionAdjudication)
	case r.Disposition == ReviewDispositionFixed && r.RemediationInvocationID == "":
		return fmt.Errorf("fixed review disposition remediation binding: %w", ErrEmptyField)
	case r.Disposition != ReviewDispositionFixed && r.RemediationInvocationID != "":
		return fmt.Errorf("non-fixed review disposition remediation binding: %w", ErrInvalidHeadBinding)
	case r.CreatedAt.IsZero():
		return fmt.Errorf("review disposition created_at: %w", ErrMissingTimestamp)
	case r.CreatedAt.Location() != time.UTC:
		return fmt.Errorf("review disposition created_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

type DispositionSupersessionCommand struct {
	ItemID      ItemID `json:"item_id"`
	ItemVersion int    `json:"item_version"`
	CommandID   string `json:"command_id"`
}

type DispositionSupersessionAuthority struct {
	Kind    DispositionSupersessionAuthorityKind `json:"kind"`
	Command *DispositionSupersessionCommand      `json:"command"`
}

type FindingDispositionSupersession struct {
	RunID                   RunID                            `json:"run_id"`
	ReversingRound          int                              `json:"reversing_round"`
	FindingID               FindingID                        `json:"finding_id"`
	SupersededRound         int                              `json:"superseded_round"`
	RemediationInvocationID InvocationID                     `json:"remediation_invocation_id"`
	DriftAuditDigest        Digest                           `json:"drift_audit_digest"`
	Authority               DispositionSupersessionAuthority `json:"authority"`
	CreatedAt               time.Time                        `json:"created_at"`
}

func (s FindingDispositionSupersession) Validate() error {
	switch {
	case s.RunID == "" || s.FindingID == "" || s.RemediationInvocationID == "":
		return fmt.Errorf("disposition supersession identity: %w", ErrEmptyID)
	case s.SupersededRound < 1:
		return fmt.Errorf("disposition supersession superseded_round %d: %w", s.SupersededRound, ErrNonPositive)
	case s.ReversingRound <= s.SupersededRound:
		return fmt.Errorf("disposition supersession reversing_round %d is not after superseded_round %d: %w",
			s.ReversingRound, s.SupersededRound, ErrDispositionSupersessionInvalid)
	case !contentaddr.Valid(string(s.DriftAuditDigest)):
		return fmt.Errorf("disposition supersession drift_audit_digest %q: %w",
			s.DriftAuditDigest, ErrDispositionSupersessionInvalid)
	case !s.Authority.Kind.valid():
		return fmt.Errorf("disposition supersession authority kind %q: %w",
			s.Authority.Kind, ErrInvalidSupersessionAuthorityKind)
	case (s.Authority.Kind == DispositionSupersessionHumanCommand) != (s.Authority.Command != nil):
		return fmt.Errorf("disposition supersession %s authority command reference: %w",
			s.Authority.Kind, ErrDispositionSupersessionInvalid)
	case s.CreatedAt.IsZero():
		return fmt.Errorf("disposition supersession created_at: %w", ErrMissingTimestamp)
	case s.CreatedAt.Location() != time.UTC:
		return fmt.Errorf("disposition supersession created_at: %w", ErrTimestampNotUTC)
	}
	identifiers := []string{string(s.RunID), string(s.FindingID), string(s.RemediationInvocationID)}
	if command := s.Authority.Command; command != nil {
		if command.ItemID == "" || command.CommandID == "" {
			return fmt.Errorf("disposition supersession authority command: %w", ErrEmptyID)
		}
		if command.ItemVersion < 1 {
			return fmt.Errorf("disposition supersession authority item_version %d: %w",
				command.ItemVersion, ErrNonPositive)
		}
		identifiers = append(identifiers, string(command.ItemID), command.CommandID)
	}
	for _, identifier := range identifiers {
		if !utf8.ValidString(identifier) {
			return fmt.Errorf("disposition supersession identifier %q: %w",
				identifier, ErrDispositionSupersessionInvalid)
		}
	}
	return nil
}

func (r ReviewRecord) Validate() error {
	switch {
	case r.InvocationID == "":
		return fmt.Errorf("review record invocation_id: %w", ErrEmptyID)
	case r.RunID == "":
		return fmt.Errorf("review record run_id: %w", ErrEmptyID)
	case r.Round < 1:
		return fmt.Errorf("review record round %d: %w", r.Round, ErrNonPositive)
	}
	if err := r.attribution().validate("review record"); err != nil {
		return err
	}
	switch {
	case !contentaddr.Valid(string(r.ConfigurationDigest)):
		return fmt.Errorf("review record configuration_digest %q: %w",
			r.ConfigurationDigest, ErrInvalidReviewCompletionEvidence)
	case !contentaddr.Valid(string(r.InstructionDigest)):
		return fmt.Errorf("review record instruction_digest %q: %w",
			r.InstructionDigest, ErrInvalidReviewCompletionEvidence)
	case r.BaseSHA == "":
		return fmt.Errorf("review record base_sha: %w", ErrEmptyField)
	case r.HeadSHA == "":
		return fmt.Errorf("review record head_sha: %w", ErrEmptyField)
	case r.CompletedAt.IsZero():
		return fmt.Errorf("review record completion time: %w", ErrMissingTimestamp)
	case r.CompletedAt.Location() != time.UTC:
		return fmt.Errorf("review record completion time: %w", ErrTimestampNotUTC)
	case !contentaddr.Valid(string(r.CompletionEvidence)):
		return fmt.Errorf("review record completion_evidence %q: %w",
			r.CompletionEvidence, ErrInvalidReviewCompletionEvidence)
	case !r.Outcome.valid():
		return fmt.Errorf("review record outcome %q: %w", r.Outcome, ErrInvalidReviewOutcome)
	}
	if r.FindingIDs != nil && len(r.FindingIDs) == 0 {
		return fmt.Errorf("review record finding_ids: empty list must be nil: %w", ErrFindingsNotCanonical)
	}
	for i, id := range r.FindingIDs {
		if id == "" {
			return fmt.Errorf("review record finding_ids[%d]: %w", i, ErrEmptyID)
		}
		if i > 0 && id <= r.FindingIDs[i-1] {
			return fmt.Errorf("review record finding_ids: %w", ErrFindingsNotCanonical)
		}
	}
	if (r.Outcome == ReviewClean) != (len(r.FindingIDs) == 0) {
		return fmt.Errorf("review record outcome disagrees with findings: %w", ErrInvalidReviewOutcome)
	}
	return nil
}

func NewReviewRecord(record ReviewRecord) (ReviewRecord, error) {
	record.CompletedAt = record.CompletedAt.UTC()
	record.Admission = detachedReviewAdmission(record.Admission)
	record.FindingIDs = slices.Clone(record.FindingIDs)
	slices.Sort(record.FindingIDs)
	record.FindingIDs = slices.Compact(record.FindingIDs)
	if len(record.FindingIDs) == 0 {
		record.FindingIDs = nil
	}
	if err := record.Validate(); err != nil {
		return ReviewRecord{}, err
	}
	return record, nil
}

type ReviewFailure struct {
	InvocationID InvocationID       `json:"invocation_id"`
	RunID        RunID              `json:"run_id"`
	Round        int                `json:"round"`
	BaseSHA      string             `json:"base_sha"`
	HeadSHA      string             `json:"head_sha"`
	Class        ReviewFailureClass `json:"class"`
	Reason       string             `json:"reason"`
	ObservedAt   time.Time          `json:"observed_at"`
}

func (f ReviewFailure) Validate() error {
	switch {
	case f.InvocationID == "" || f.RunID == "":
		return fmt.Errorf("review failure identity: %w", ErrEmptyID)
	case f.Round < 1:
		return fmt.Errorf("review failure round %d: %w", f.Round, ErrNonPositive)
	case f.BaseSHA == "" || f.HeadSHA == "" || f.Reason == "":
		return fmt.Errorf("review failure binding: %w", ErrEmptyField)
	case !f.Class.valid():
		return fmt.Errorf("review failure class %q: %w", f.Class, ErrInvalidReviewFailureClass)
	case f.ObservedAt.IsZero():
		return fmt.Errorf("review failure observed_at: %w", ErrMissingTimestamp)
	case f.ObservedAt.Location() != time.UTC:
		return fmt.Errorf("review failure observed_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

type ReviewRetry struct {
	RunID        RunID        `json:"run_id"`
	InvocationID InvocationID `json:"invocation_id"`
	Round        int          `json:"round"`
	BaseSHA      string       `json:"base_sha"`
	HeadSHA      string       `json:"head_sha"`
	ObservedAt   time.Time    `json:"observed_at"`
	Reason       string       `json:"reason"`
}

func (r ReviewRetry) Validate() error {
	switch {
	case r.RunID == "" || r.InvocationID == "":
		return fmt.Errorf("review retry identity: %w", ErrEmptyID)
	case r.Round < 1:
		return fmt.Errorf("review retry round %d: %w", r.Round, ErrNonPositive)
	case r.BaseSHA == "" || r.HeadSHA == "" || r.Reason == "":
		return fmt.Errorf("review retry binding: %w", ErrEmptyField)
	case r.ObservedAt.IsZero():
		return fmt.Errorf("review retry observed_at: %w", ErrMissingTimestamp)
	case r.ObservedAt.Location() != time.UTC:
		return fmt.Errorf("review retry observed_at: %w", ErrTimestampNotUTC)
	}
	return nil
}
