package domain

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	DuplicateSearchEncodingVersion = 1
	MaxDuplicateSearchCandidates   = 100
	MaxDuplicateSearchTitleBytes   = 256
	MaxDuplicateSearchReasonBytes  = 1024
	MaxDuplicateSearchBytes        = 256 << 10

	duplicateSearchHandlePrefix = "candidate-"
)

func DuplicateSearchHandle(ordinal int) string {
	return duplicateSearchHandlePrefix + strconv.Itoa(ordinal)
}

type DuplicateSearchCandidate struct {
	Handle string `json:"handle"`
	Number int    `json:"number"`
	Title  string `json:"title"`
}

type DuplicateSearch struct {
	EncodingVersion    int                        `json:"encoding_version"`
	RunID              RunID                      `json:"run_id"`
	AdjudicationDigest Digest                     `json:"adjudication_digest"`
	FindingID          FindingID                  `json:"finding_id"`
	Kind               FollowUpSourceKind         `json:"kind"`
	Repository         FollowUpFilingRepository   `json:"repository"`
	CandidateLimit     int                        `json:"candidate_limit"`
	Truncated          bool                       `json:"truncated"`
	Candidates         []DuplicateSearchCandidate `json:"candidates"`
	DuplicateOf        string                     `json:"duplicate_of"`
	Confidence         AdjudicationConfidence     `json:"confidence"`
	Reason             string                     `json:"reason"`
	CreatedAt          time.Time                  `json:"created_at"`
	Digest             Digest                     `json:"digest"`
}

type canonicalDuplicateSearch struct {
	EncodingVersion    int                        `json:"encoding_version"`
	RunID              RunID                      `json:"run_id"`
	AdjudicationDigest Digest                     `json:"adjudication_digest"`
	FindingID          FindingID                  `json:"finding_id"`
	Kind               FollowUpSourceKind         `json:"kind"`
	Repository         FollowUpFilingRepository   `json:"repository"`
	CandidateLimit     int                        `json:"candidate_limit"`
	Truncated          bool                       `json:"truncated"`
	Candidates         []DuplicateSearchCandidate `json:"candidates"`
	DuplicateOf        string                     `json:"duplicate_of"`
	Confidence         AdjudicationConfidence     `json:"confidence"`
	Reason             string                     `json:"reason"`
	CreatedAt          time.Time                  `json:"created_at"`
}

type DuplicateSearchInput struct {
	RunID              RunID
	AdjudicationDigest Digest
	FindingID          FindingID
	Kind               FollowUpSourceKind
	Repository         FollowUpFilingRepository
	CandidateLimit     int
	Truncated          bool
	Candidates         []DuplicateSearchCandidate
	DuplicateOf        string
	Confidence         AdjudicationConfidence
	Reason             string
	CreatedAt          time.Time
}

func NewDuplicateSearch(input DuplicateSearchInput) (DuplicateSearch, error) {
	candidates := append([]DuplicateSearchCandidate{}, input.Candidates...)
	search := DuplicateSearch{
		EncodingVersion:    DuplicateSearchEncodingVersion,
		RunID:              input.RunID,
		AdjudicationDigest: input.AdjudicationDigest,
		FindingID:          input.FindingID,
		Kind:               input.Kind,
		Repository:         input.Repository,
		CandidateLimit:     input.CandidateLimit,
		Truncated:          input.Truncated,
		Candidates:         candidates,
		DuplicateOf:        input.DuplicateOf,
		Confidence:         input.Confidence,
		Reason:             input.Reason,
		CreatedAt:          input.CreatedAt,
	}
	digest, err := search.ComputeDigest()
	if err != nil {
		return DuplicateSearch{}, err
	}
	search.Digest = digest
	if err := search.Validate(); err != nil {
		return DuplicateSearch{}, err
	}
	return search, nil
}

func (s DuplicateSearch) IsNew() bool { return s.DuplicateOf == "" }

func (s DuplicateSearch) Validate() error {
	if s.EncodingVersion != DuplicateSearchEncodingVersion {
		return fmt.Errorf("duplicate search encoding_version %d: %w", s.EncodingVersion, ErrDuplicateSearchInconsistent)
	}
	if s.RunID == "" {
		return fmt.Errorf("duplicate search run_id: %w", ErrEmptyID)
	}
	if s.FindingID == "" {
		return fmt.Errorf("duplicate search finding_id: %w", ErrEmptyID)
	}
	for _, field := range []struct{ label, text string }{
		{"run_id", string(s.RunID)}, {"finding_id", string(s.FindingID)},
	} {
		if !utf8.ValidString(field.text) {
			return fmt.Errorf("duplicate search %s %q: %w", field.label, field.text, ErrDuplicateSearchInconsistent)
		}
	}
	if !contentaddr.Valid(string(s.AdjudicationDigest)) {
		return fmt.Errorf("duplicate search adjudication_digest %q: %w", s.AdjudicationDigest, ErrDuplicateSearchInconsistent)
	}
	if !s.Kind.valid() {
		return fmt.Errorf("duplicate search kind %q: %w", s.Kind, ErrDuplicateSearchInconsistent)
	}
	if err := s.Repository.Validate(); err != nil {
		return fmt.Errorf("duplicate search repository: %w", err)
	}
	if s.CandidateLimit < 1 || s.CandidateLimit > MaxDuplicateSearchCandidates {
		return fmt.Errorf("duplicate search candidate_limit %d: %w", s.CandidateLimit, ErrDuplicateSearchInconsistent)
	}
	if s.Candidates == nil || len(s.Candidates) > s.CandidateLimit {
		return fmt.Errorf("duplicate search candidates over limit %d: %w", s.CandidateLimit, ErrDuplicateSearchInconsistent)
	}
	numbers := make(map[int]bool, len(s.Candidates))
	for index, candidate := range s.Candidates {
		if candidate.Handle != DuplicateSearchHandle(index+1) {
			return fmt.Errorf("duplicate search candidate %d handle %q: %w",
				index+1, candidate.Handle, ErrDuplicateSearchInconsistent)
		}
		if candidate.Number <= 0 || numbers[candidate.Number] {
			return fmt.Errorf("duplicate search candidate %q number %d: %w",
				candidate.Handle, candidate.Number, ErrDuplicateSearchInconsistent)
		}
		numbers[candidate.Number] = true
		if err := validateDuplicateSearchText(candidate.Title, MaxDuplicateSearchTitleBytes); err != nil {
			return fmt.Errorf("duplicate search candidate %q title: %w", candidate.Handle, err)
		}
	}
	if _, ok := s.withHandle(s.DuplicateOf); s.DuplicateOf != "" && !ok {
		return fmt.Errorf("duplicate search duplicate_of %q names no candidate: %w",
			s.DuplicateOf, ErrDuplicateSearchInconsistent)
	}
	if len(s.Candidates) == 0 {
		if s.Confidence != "" || s.Reason != "" {
			return fmt.Errorf("duplicate search without candidates carries a judgment: %w", ErrDuplicateSearchInconsistent)
		}
	} else {
		if !s.Confidence.valid() {
			return fmt.Errorf("duplicate search confidence %q: %w", s.Confidence, ErrInvalidAdjudicationConfidence)
		}
		if strings.TrimSpace(s.Reason) == "" {
			return fmt.Errorf("duplicate search reason: %w", ErrEmptyField)
		}
		if err := validateDuplicateSearchText(s.Reason, MaxDuplicateSearchReasonBytes); err != nil {
			return fmt.Errorf("duplicate search reason: %w", err)
		}
	}
	if s.CreatedAt.IsZero() {
		return fmt.Errorf("duplicate search created_at: %w", ErrMissingTimestamp)
	}
	if s.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("duplicate search created_at: %w", ErrTimestampNotUTC)
	}
	if !contentaddr.Valid(string(s.Digest)) {
		return fmt.Errorf("duplicate search digest %q: %w", s.Digest, ErrDuplicateSearchDigestMismatch)
	}
	computed, err := s.ComputeDigest()
	if err != nil {
		return err
	}
	if s.Digest != computed {
		return fmt.Errorf("duplicate search digest %q, content resolves to %q: %w",
			s.Digest, computed, ErrDuplicateSearchDigestMismatch)
	}
	return nil
}

func (s DuplicateSearch) DuplicateIssue() (int, bool) {
	if s.DuplicateOf == "" {
		return 0, false
	}
	candidate, ok := s.withHandle(s.DuplicateOf)
	return candidate.Number, ok
}

func (s DuplicateSearch) withHandle(handle string) (DuplicateSearchCandidate, bool) {
	for _, candidate := range s.Candidates {
		if candidate.Handle == handle {
			return candidate, true
		}
	}
	return DuplicateSearchCandidate{}, false
}

func validateDuplicateSearchText(text string, limit int) error {
	if len(text) > limit {
		return fmt.Errorf("%d bytes over %d: %w", len(text), limit, ErrDuplicateSearchInconsistent)
	}
	if !utf8.ValidString(text) || strings.ContainsFunc(text, unicode.IsControl) {
		return fmt.Errorf("invalid text: %w", ErrDuplicateSearchInconsistent)
	}
	return nil
}

func (s DuplicateSearch) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(canonicalDuplicateSearch{
		EncodingVersion:    s.EncodingVersion,
		RunID:              s.RunID,
		AdjudicationDigest: s.AdjudicationDigest,
		FindingID:          s.FindingID,
		Kind:               s.Kind,
		Repository:         s.Repository,
		CandidateLimit:     s.CandidateLimit,
		Truncated:          s.Truncated,
		Candidates:         s.Candidates,
		DuplicateOf:        s.DuplicateOf,
		Confidence:         s.Confidence,
		Reason:             s.Reason,
		CreatedAt:          s.CreatedAt,
	})
	if err != nil {
		return "", fmt.Errorf("duplicate search canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (s DuplicateSearch) Encode() ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("duplicate search encode: %w", err)
	}
	return body, nil
}

func DecodeDuplicateSearch(body []byte) (DuplicateSearch, error) {
	var search DuplicateSearch
	if err := strictjson.Decode(body, &search, strictjson.RejectInvalidUTF8, MaxDuplicateSearchBytes); err != nil {
		return DuplicateSearch{}, fmt.Errorf("duplicate search decode: %w", err)
	}
	if err := search.Validate(); err != nil {
		return DuplicateSearch{}, err
	}
	return search, nil
}
