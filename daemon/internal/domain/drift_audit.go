package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	DriftAuditEncodingVersion = 1
	MaxDriftAuditBytes        = MaxFindingAdjudicationBytes
)

func ParseDriftAuditRoute(value string) (DriftAuditRoute, error) {
	route := DriftAuditRoute(value)
	if !route.valid() {
		return "", fmt.Errorf("drift audit route %q: %w", value, ErrInvalidDriftAuditRoute)
	}
	return route, nil
}

type DriftReversal struct {
	FindingID FindingID `json:"finding_id"`
	Undo      string    `json:"undo"`
	Rationale string    `json:"rationale"`
}

func (r DriftReversal) Validate() error {
	if r.FindingID == "" {
		return fmt.Errorf("drift reversal finding_id: %w", ErrEmptyID)
	}
	if !utf8.ValidString(string(r.FindingID)) {
		return fmt.Errorf("drift reversal finding_id %q: %w", r.FindingID, ErrDriftAuditInconsistent)
	}
	for _, field := range []struct{ label, text string }{
		{"undo", r.Undo}, {"rationale", r.Rationale},
	} {
		if strings.TrimSpace(field.text) == "" {
			return fmt.Errorf("drift reversal %q %s: %w", r.FindingID, field.label, ErrEmptyField)
		}
		if !utf8.ValidString(field.text) {
			return fmt.Errorf("drift reversal %q %s: %w", r.FindingID, field.label, ErrDriftAuditInconsistent)
		}
	}
	return nil
}

type DriftAudit struct {
	EncodingVersion      int                    `json:"encoding_version"`
	RunID                RunID                  `json:"run_id"`
	Round                int                    `json:"round"`
	BaseSHA              string                 `json:"base_sha"`
	HeadSHA              string                 `json:"head_sha"`
	ApprovedSpecDigest   Digest                 `json:"approved_spec_digest"`
	ResolvedPolicyDigest Digest                 `json:"resolved_policy_digest"`
	Verdict              DriftVerdict           `json:"verdict"`
	Confidence           AdjudicationConfidence `json:"confidence"`
	Reversals            []DriftReversal        `json:"reversals"`
	Explanation          string                 `json:"explanation"`
	CreatedAt            time.Time              `json:"created_at"`
	Digest               Digest                 `json:"digest"`
}

type canonicalDriftAudit struct {
	EncodingVersion      int                    `json:"encoding_version"`
	RunID                RunID                  `json:"run_id"`
	Round                int                    `json:"round"`
	BaseSHA              string                 `json:"base_sha"`
	HeadSHA              string                 `json:"head_sha"`
	ApprovedSpecDigest   Digest                 `json:"approved_spec_digest"`
	ResolvedPolicyDigest Digest                 `json:"resolved_policy_digest"`
	Verdict              DriftVerdict           `json:"verdict"`
	Confidence           AdjudicationConfidence `json:"confidence"`
	Reversals            []DriftReversal        `json:"reversals"`
	Explanation          string                 `json:"explanation"`
	CreatedAt            time.Time              `json:"created_at"`
}

type DriftAuditInput struct {
	RunID                RunID
	Round                int
	BaseSHA              string
	HeadSHA              string
	ApprovedSpecDigest   Digest
	ResolvedPolicyDigest Digest
	Verdict              DriftVerdict
	Confidence           AdjudicationConfidence
	Reversals            []DriftReversal
	Explanation          string
	CreatedAt            time.Time
}

func NewDriftAudit(input DriftAuditInput) (DriftAudit, error) {
	reversals := append([]DriftReversal{}, input.Reversals...)
	slices.SortStableFunc(reversals, func(a, b DriftReversal) int {
		return strings.Compare(string(a.FindingID), string(b.FindingID))
	})
	audit := DriftAudit{
		EncodingVersion:      DriftAuditEncodingVersion,
		RunID:                input.RunID,
		Round:                input.Round,
		BaseSHA:              input.BaseSHA,
		HeadSHA:              input.HeadSHA,
		ApprovedSpecDigest:   input.ApprovedSpecDigest,
		ResolvedPolicyDigest: input.ResolvedPolicyDigest,
		Verdict:              input.Verdict,
		Confidence:           input.Confidence,
		Reversals:            reversals,
		Explanation:          input.Explanation,
		CreatedAt:            input.CreatedAt,
	}
	digest, err := audit.ComputeDigest()
	if err != nil {
		return DriftAudit{}, err
	}
	audit.Digest = digest
	if err := audit.Validate(); err != nil {
		return DriftAudit{}, err
	}
	return audit, nil
}

func (a DriftAudit) Validate() error {
	if a.EncodingVersion != DriftAuditEncodingVersion {
		return fmt.Errorf("drift audit encoding_version %d: %w", a.EncodingVersion, ErrDriftAuditInconsistent)
	}
	if a.RunID == "" {
		return fmt.Errorf("drift audit run_id: %w", ErrEmptyID)
	}
	if a.Round < 1 {
		return fmt.Errorf("drift audit round %d: %w", a.Round, ErrNonPositive)
	}
	if a.BaseSHA == "" || a.HeadSHA == "" {
		return fmt.Errorf("drift audit commits %q..%q: %w", a.BaseSHA, a.HeadSHA, ErrEmptyField)
	}
	for _, field := range []struct{ label, text string }{
		{"run_id", string(a.RunID)}, {"base_sha", a.BaseSHA}, {"head_sha", a.HeadSHA},
	} {
		if !utf8.ValidString(field.text) {
			return fmt.Errorf("drift audit %s %q: %w", field.label, field.text, ErrDriftAuditInconsistent)
		}
	}
	if !contentaddr.Valid(string(a.ApprovedSpecDigest)) {
		return fmt.Errorf("drift audit approved_spec_digest %q: %w", a.ApprovedSpecDigest, ErrDriftAuditInconsistent)
	}
	if !contentaddr.Valid(string(a.ResolvedPolicyDigest)) {
		return fmt.Errorf("drift audit resolved_policy_digest %q: %w", a.ResolvedPolicyDigest, ErrDriftAuditInconsistent)
	}
	if !a.Verdict.valid() {
		return fmt.Errorf("drift audit verdict %q: %w", a.Verdict, ErrInvalidDriftVerdict)
	}
	if !a.Confidence.valid() {
		return fmt.Errorf("drift audit confidence %q: %w", a.Confidence, ErrInvalidAdjudicationConfidence)
	}
	if a.Reversals == nil {
		return fmt.Errorf("drift audit reversals absent: %w", ErrDriftAuditInconsistent)
	}
	switch a.Verdict {
	case DriftVerdictOverHardened:
		if len(a.Reversals) == 0 {
			return fmt.Errorf("drift audit verdict %q without reversals: %w", a.Verdict, ErrDriftAuditInconsistent)
		}
	case DriftVerdictConverged, DriftVerdictStuck:
		if len(a.Reversals) != 0 {
			return fmt.Errorf("drift audit verdict %q with %d reversals: %w",
				a.Verdict, len(a.Reversals), ErrDriftAuditInconsistent)
		}
	}
	for i, reversal := range a.Reversals {
		if err := reversal.Validate(); err != nil {
			return err
		}
		if i > 0 && reversal.FindingID <= a.Reversals[i-1].FindingID {
			return fmt.Errorf("drift audit reversal %q order: %w", reversal.FindingID, ErrFindingsNotCanonical)
		}
	}
	if strings.TrimSpace(a.Explanation) == "" {
		return fmt.Errorf("drift audit explanation: %w", ErrEmptyField)
	}
	if !utf8.ValidString(a.Explanation) {
		return fmt.Errorf("drift audit explanation: %w", ErrDriftAuditInconsistent)
	}
	if a.CreatedAt.IsZero() {
		return fmt.Errorf("drift audit created_at: %w", ErrMissingTimestamp)
	}
	if a.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("drift audit created_at: %w", ErrTimestampNotUTC)
	}
	if !contentaddr.Valid(string(a.Digest)) {
		return fmt.Errorf("drift audit digest %q: %w", a.Digest, ErrDriftAuditDigestMismatch)
	}
	computed, err := a.ComputeDigest()
	if err != nil {
		return err
	}
	if a.Digest != computed {
		return fmt.Errorf("drift audit digest %q, content resolves to %q: %w",
			a.Digest, computed, ErrDriftAuditDigestMismatch)
	}
	return nil
}

func (a DriftAudit) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(canonicalDriftAudit{
		EncodingVersion:      a.EncodingVersion,
		RunID:                a.RunID,
		Round:                a.Round,
		BaseSHA:              a.BaseSHA,
		HeadSHA:              a.HeadSHA,
		ApprovedSpecDigest:   a.ApprovedSpecDigest,
		ResolvedPolicyDigest: a.ResolvedPolicyDigest,
		Verdict:              a.Verdict,
		Confidence:           a.Confidence,
		Reversals:            a.Reversals,
		Explanation:          a.Explanation,
		CreatedAt:            a.CreatedAt,
	})
	if err != nil {
		return "", fmt.Errorf("drift audit canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (a DriftAudit) Encode() ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("drift audit encode: %w", err)
	}
	return body, nil
}

func DecodeDriftAudit(body []byte) (DriftAudit, error) {
	var audit DriftAudit
	if err := strictjson.Decode(body, &audit, strictjson.RejectInvalidUTF8, MaxDriftAuditBytes); err != nil {
		return DriftAudit{}, fmt.Errorf("drift audit decode: %w", err)
	}
	if err := audit.Validate(); err != nil {
		return DriftAudit{}, err
	}
	return audit, nil
}
