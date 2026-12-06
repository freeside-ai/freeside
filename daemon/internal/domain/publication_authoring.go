package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	PublicationAuthoringEncodingVersion = 1

	MaxPublicationAuthoringTitleBytes          = 256
	MaxPublicationAuthoringBodyBytes           = 32 << 10
	MaxPublicationAuthoringReviewerNotesBytes  = 8 << 10
	MaxPublicationAuthoringOutcomeSummaryBytes = 8 << 10
	MaxPublicationEvidenceRefs                 = 64
	MaxPublicationProducerFieldBytes           = 256
	MaxPublicationAuthoringBytes               = 128 << 10
)

type PublicationEvidenceReference struct {
	ArtifactID ArtifactID `json:"artifact_id"`
	Digest     Digest     `json:"digest"`
}

type PublicationProducer struct {
	Site        string `json:"site"`
	Producer    string `json:"producer"`
	InputDigest Digest `json:"input_digest"`
}

type PublicationAuthoring struct {
	EncodingVersion  int                            `json:"encoding_version"`
	RunID            RunID                          `json:"run_id"`
	Title            string                         `json:"title"`
	Body             string                         `json:"body"`
	ReviewerNotes    *string                        `json:"reviewer_notes"`
	EvidenceRefs     []PublicationEvidenceReference `json:"evidence_refs"`
	OutcomeSummary   string                         `json:"outcome_summary"`
	Producer         PublicationProducer            `json:"producer"`
	SensitivityClass SensitivityClass               `json:"sensitivity_class"`
	CreatedAt        time.Time                      `json:"created_at"`
	Digest           Digest                         `json:"digest"`
}

type canonicalPublicationAuthoring struct {
	EncodingVersion  int                            `json:"encoding_version"`
	RunID            RunID                          `json:"run_id"`
	Title            string                         `json:"title"`
	Body             string                         `json:"body"`
	ReviewerNotes    *string                        `json:"reviewer_notes"`
	EvidenceRefs     []PublicationEvidenceReference `json:"evidence_refs"`
	OutcomeSummary   string                         `json:"outcome_summary"`
	Producer         PublicationProducer            `json:"producer"`
	SensitivityClass SensitivityClass               `json:"sensitivity_class"`
	CreatedAt        time.Time                      `json:"created_at"`
}

type PublicationAuthoringInput struct {
	RunID            RunID
	Title            string
	Body             string
	ReviewerNotes    *string
	EvidenceRefs     []PublicationEvidenceReference
	OutcomeSummary   string
	Producer         PublicationProducer
	SensitivityClass SensitivityClass
	CreatedAt        time.Time
}

func NewPublicationAuthoring(in PublicationAuthoringInput) (PublicationAuthoring, error) {
	refs := slices.Clone(in.EvidenceRefs)
	if refs == nil {
		refs = []PublicationEvidenceReference{}
	}
	artifact := PublicationAuthoring{
		EncodingVersion:  PublicationAuthoringEncodingVersion,
		RunID:            in.RunID,
		Title:            in.Title,
		Body:             in.Body,
		ReviewerNotes:    clonePtr(in.ReviewerNotes),
		EvidenceRefs:     refs,
		OutcomeSummary:   in.OutcomeSummary,
		Producer:         in.Producer,
		SensitivityClass: in.SensitivityClass,
		CreatedAt:        in.CreatedAt,
	}
	digest, err := artifact.ComputeDigest()
	if err != nil {
		return PublicationAuthoring{}, err
	}
	artifact.Digest = digest
	if err := artifact.Validate(); err != nil {
		return PublicationAuthoring{}, err
	}
	return artifact, nil
}

func (a PublicationAuthoring) Validate() error {
	if a.EncodingVersion != PublicationAuthoringEncodingVersion {
		return fmt.Errorf("publication authoring encoding_version %d: %w", a.EncodingVersion, ErrPublicationAuthoringInconsistent)
	}
	if a.RunID == "" {
		return fmt.Errorf("publication authoring run_id: %w", ErrEmptyID)
	}
	for _, f := range []struct {
		name  string
		value string
		max   int
	}{
		{"title", a.Title, MaxPublicationAuthoringTitleBytes},
		{"body", a.Body, MaxPublicationAuthoringBodyBytes},
		{"outcome_summary", a.OutcomeSummary, MaxPublicationAuthoringOutcomeSummaryBytes},
	} {
		if f.value == "" {
			return fmt.Errorf("publication authoring %s: %w", f.name, ErrEmptyField)
		}
		if !utf8.ValidString(f.value) {
			return fmt.Errorf("publication authoring %s: %w", f.name, ErrPublicationAuthoringInconsistent)
		}
		if len(f.value) > f.max {
			return fmt.Errorf("publication authoring %s exceeds %d bytes: %w", f.name, f.max, ErrPublicationAuthoringInconsistent)
		}
	}
	if a.ReviewerNotes != nil {
		if !utf8.ValidString(*a.ReviewerNotes) {
			return fmt.Errorf("publication authoring reviewer_notes: %w", ErrPublicationAuthoringInconsistent)
		}
		if len(*a.ReviewerNotes) > MaxPublicationAuthoringReviewerNotesBytes {
			return fmt.Errorf("publication authoring reviewer_notes exceeds %d bytes: %w",
				MaxPublicationAuthoringReviewerNotesBytes, ErrPublicationAuthoringInconsistent)
		}
	}
	if err := a.validateEvidenceRefs(); err != nil {
		return err
	}
	if err := a.validateProducer(); err != nil {
		return err
	}
	if !a.SensitivityClass.valid() {
		return fmt.Errorf("publication authoring sensitivity_class %q: %w", a.SensitivityClass, ErrInvalidSensitivityClass)
	}
	if a.CreatedAt.IsZero() {
		return fmt.Errorf("publication authoring created_at: %w", ErrMissingTimestamp)
	}
	if a.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("publication authoring created_at: %w", ErrTimestampNotUTC)
	}
	if !contentaddr.Valid(string(a.Digest)) {
		return fmt.Errorf("publication authoring digest %q: %w", a.Digest, ErrPublicationAuthoringDigestMismatch)
	}
	computed, err := a.ComputeDigest()
	if err != nil {
		return err
	}
	if a.Digest != computed {
		return fmt.Errorf("publication authoring digest %q, content resolves to %q: %w",
			a.Digest, computed, ErrPublicationAuthoringDigestMismatch)
	}
	return nil
}

func (a PublicationAuthoring) validateEvidenceRefs() error {
	if a.EvidenceRefs == nil {
		return fmt.Errorf("publication authoring evidence_refs: %w", ErrPublicationAuthoringInconsistent)
	}
	if len(a.EvidenceRefs) > MaxPublicationEvidenceRefs {
		return fmt.Errorf("publication authoring evidence_refs %d exceeds %d: %w",
			len(a.EvidenceRefs), MaxPublicationEvidenceRefs, ErrPublicationAuthoringInconsistent)
	}
	seen := make(map[ArtifactID]struct{}, len(a.EvidenceRefs))
	for _, ref := range a.EvidenceRefs {
		if ref.ArtifactID == "" {
			return fmt.Errorf("publication authoring evidence reference id: %w", ErrEmptyID)
		}
		if ref.Digest == "" {
			return fmt.Errorf("publication authoring evidence reference %q digest: %w", ref.ArtifactID, ErrEmptyField)
		}
		if _, dup := seen[ref.ArtifactID]; dup {
			return fmt.Errorf("publication authoring evidence reference %q: %w", ref.ArtifactID, ErrDuplicate)
		}
		seen[ref.ArtifactID] = struct{}{}
	}
	return nil
}

func (a PublicationAuthoring) validateProducer() error {
	for _, f := range []struct {
		name  string
		value string
	}{
		{"producer.site", a.Producer.Site},
		{"producer.producer", a.Producer.Producer},
	} {
		if f.value == "" {
			return fmt.Errorf("publication authoring %s: %w", f.name, ErrEmptyField)
		}
		if !utf8.ValidString(f.value) {
			return fmt.Errorf("publication authoring %s: %w", f.name, ErrPublicationAuthoringInconsistent)
		}
		if len(f.value) > MaxPublicationProducerFieldBytes {
			return fmt.Errorf("publication authoring %s exceeds %d bytes: %w",
				f.name, MaxPublicationProducerFieldBytes, ErrPublicationAuthoringInconsistent)
		}
	}
	if !contentaddr.Valid(string(a.Producer.InputDigest)) {
		return fmt.Errorf("publication authoring producer.input_digest %q: %w",
			a.Producer.InputDigest, ErrPublicationAuthoringInconsistent)
	}
	return nil
}

func (a PublicationAuthoring) canonical() canonicalPublicationAuthoring {
	return canonicalPublicationAuthoring{
		EncodingVersion:  a.EncodingVersion,
		RunID:            a.RunID,
		Title:            a.Title,
		Body:             a.Body,
		ReviewerNotes:    a.ReviewerNotes,
		EvidenceRefs:     a.EvidenceRefs,
		OutcomeSummary:   a.OutcomeSummary,
		Producer:         a.Producer,
		SensitivityClass: a.SensitivityClass,
		CreatedAt:        a.CreatedAt,
	}
}

func (a PublicationAuthoring) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(a.canonical())
	if err != nil {
		return "", fmt.Errorf("publication authoring canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (a PublicationAuthoring) Encode() ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("publication authoring encode: %w", err)
	}
	if len(body) > MaxPublicationAuthoringBytes {
		return nil, fmt.Errorf("publication authoring encoded size %d exceeds %d bytes: %w",
			len(body), MaxPublicationAuthoringBytes, ErrPublicationAuthoringInconsistent)
	}
	return body, nil
}

func DecodePublicationAuthoring(body []byte) (PublicationAuthoring, error) {
	var artifact PublicationAuthoring
	if err := strictjson.Decode(body, &artifact, strictjson.RejectInvalidUTF8, MaxPublicationAuthoringBytes); err != nil {
		return PublicationAuthoring{}, fmt.Errorf("publication authoring decode: %w", err)
	}
	if err := artifact.Validate(); err != nil {
		return PublicationAuthoring{}, err
	}
	return artifact, nil
}
