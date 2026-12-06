package domain

import (
	"fmt"
	"time"
)

type ExportRejection struct {
	InvocationID  InvocationID             `json:"invocation_id"`
	AdmissionID   Digest                   `json:"admission_id"`
	Findings      []ExportRejectionFinding `json:"findings"`
	TotalFindings int                      `json:"total_findings"`
	RecordedAt    time.Time                `json:"recorded_at"`
}

type ExportRejectionFinding struct {
	Kind    string `json:"kind"`
	Path    string `json:"path,omitempty"`
	PathHex string `json:"path_hex,omitempty"`
	Rule    string `json:"rule,omitempty"`
	Line    int    `json:"line,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type ExportRejectionInput struct {
	InvocationID  InvocationID
	AdmissionID   Digest
	Findings      []ExportRejectionFinding
	TotalFindings int
	RecordedAt    time.Time
}

func NewExportRejection(in ExportRejectionInput) (ExportRejection, error) {
	r := ExportRejection{
		InvocationID:  in.InvocationID,
		AdmissionID:   in.AdmissionID,
		Findings:      append([]ExportRejectionFinding(nil), in.Findings...),
		TotalFindings: in.TotalFindings,
		RecordedAt:    in.RecordedAt.UTC(),
	}
	if err := r.Validate(); err != nil {
		return ExportRejection{}, err
	}
	return r, nil
}

func (r ExportRejection) Validate() error {
	if r.InvocationID == "" {
		return fmt.Errorf("export rejection invocation_id: %w", ErrEmptyID)
	}
	if r.AdmissionID == "" {
		return fmt.Errorf("export rejection %s admission_id: %w", r.InvocationID, ErrEmptyID)
	}
	if len(r.Findings) == 0 {
		return fmt.Errorf("export rejection %s: %w", r.InvocationID, ErrExportRejectionEmpty)
	}
	if r.TotalFindings < len(r.Findings) {
		return fmt.Errorf("export rejection %s total_findings %d below retained %d: %w",
			r.InvocationID, r.TotalFindings, len(r.Findings), ErrOutcomeInconsistent)
	}
	for i, f := range r.Findings {
		if f.Kind == "" {
			return fmt.Errorf("export rejection %s finding %d kind: %w", r.InvocationID, i, ErrEmptyField)
		}
		if f.Path != "" && f.PathHex != "" {
			return fmt.Errorf("export rejection %s finding %d: %w", r.InvocationID, i, ErrFindingPathConflict)
		}
	}
	if r.RecordedAt.IsZero() {
		return fmt.Errorf("export rejection %s recorded_at: %w", r.InvocationID, ErrMissingTimestamp)
	}
	if r.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("export rejection %s recorded_at: %w", r.InvocationID, ErrTimestampNotUTC)
	}
	return nil
}

func ValidateExportRejectionBinding(a ExecutionAdmission, r ExportRejection) error {
	if r.InvocationID != a.InvocationID || r.AdmissionID != a.ID {
		return fmt.Errorf("export rejection %s disagrees with admission %s: %w",
			r.InvocationID, a.InvocationID, ErrParentKeyMismatch)
	}
	if r.RecordedAt.Before(a.AdmittedAt) {
		return fmt.Errorf("export rejection %s recorded %s, admitted %s: %w",
			r.InvocationID, r.RecordedAt, a.AdmittedAt, ErrTimestampOutOfOrder)
	}
	return nil
}
