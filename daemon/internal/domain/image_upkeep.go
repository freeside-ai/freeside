package domain

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

var (
	ErrImageUpkeepRefusalInvalid       = errors.New("image upkeep refusal is invalid")
	ErrImageUpkeepRefusalInconsistent  = errors.New("image upkeep refusal id does not match its content")
	ErrInvalidImageUpkeepRefusalClass  = errors.New("invalid image upkeep refusal class")
	ErrRepositoryTipObservationInvalid = errors.New("repository tip observation is invalid")
)

const imageUpkeepRefusalEncodingVersion = "freeside.image-upkeep-refusal/v1"

const MaxImageUpkeepDetailBytes = 4096

const maxRepositoryBranchBytes = 255

type ImageUpkeepRefusalClass string

const (
	ImageUpkeepRefusalPolicy              ImageUpkeepRefusalClass = "policy"
	ImageUpkeepRefusalRepair              ImageUpkeepRefusalClass = "repair"
	ImageUpkeepRefusalHostFault           ImageUpkeepRefusalClass = "host_fault"
	ImageUpkeepRefusalGoModuleDelta       ImageUpkeepRefusalClass = "go_module_delta"
	ImageUpkeepRefusalUnsupportedNPMInput ImageUpkeepRefusalClass = "unsupported_npm_input"
	ImageUpkeepRefusalSwiftPackageDelta   ImageUpkeepRefusalClass = "swift_package_delta"
)

var AllImageUpkeepRefusalClasses = []ImageUpkeepRefusalClass{
	ImageUpkeepRefusalPolicy, ImageUpkeepRefusalRepair, ImageUpkeepRefusalHostFault,
	ImageUpkeepRefusalGoModuleDelta, ImageUpkeepRefusalUnsupportedNPMInput,
	ImageUpkeepRefusalSwiftPackageDelta,
}

func (c ImageUpkeepRefusalClass) valid() bool {
	switch c {
	case ImageUpkeepRefusalPolicy, ImageUpkeepRefusalRepair, ImageUpkeepRefusalHostFault,
		ImageUpkeepRefusalGoModuleDelta, ImageUpkeepRefusalUnsupportedNPMInput,
		ImageUpkeepRefusalSwiftPackageDelta:
		return true
	default:
		return false
	}
}

type ImageUpkeepClauseFinding struct {
	Clause RebuildRefusal `json:"clause"`
	Detail string         `json:"detail"`
}

func (f ImageUpkeepClauseFinding) validate() error {
	if !f.Clause.valid() {
		return fmt.Errorf("image upkeep finding clause %q: %w", f.Clause, ErrImageUpkeepRefusalInvalid)
	}
	if !utf8.ValidString(f.Detail) {
		return fmt.Errorf("image upkeep finding detail is not UTF-8: %w", ErrImageUpkeepRefusalInvalid)
	}
	if len(f.Detail) > MaxImageUpkeepDetailBytes {
		return fmt.Errorf("image upkeep finding detail is %d bytes, limit %d: %w",
			len(f.Detail), MaxImageUpkeepDetailBytes, ErrImageUpkeepRefusalInvalid)
	}
	return nil
}

func compareImageUpkeepFindings(a, b ImageUpkeepClauseFinding) int {
	return cmp.Or(cmp.Compare(a.Clause, b.Clause), cmp.Compare(a.Detail, b.Detail))
}

type ImageUpkeepRefusal struct {
	ID                  Digest                     `json:"id"`
	RepositoryID        int64                      `json:"repository_id"`
	Repository          string                     `json:"repository"`
	Harness             HarnessClientKind          `json:"harness"`
	TipSHA              string                     `json:"tip_sha"`
	MeasuredFromImageID Digest                     `json:"measured_from_image_id"`
	Class               ImageUpkeepRefusalClass    `json:"class"`
	Findings            []ImageUpkeepClauseFinding `json:"findings"`
	RecordedAt          time.Time                  `json:"recorded_at"`
}

type ImageUpkeepRefusalInput struct {
	RepositoryID        int64
	Repository          string
	Harness             HarnessClientKind
	TipSHA              string
	MeasuredFromImageID Digest
	Class               ImageUpkeepRefusalClass
	Findings            []ImageUpkeepClauseFinding
	RecordedAt          time.Time
}

type canonicalImageUpkeepRefusal struct {
	Version             string                     `json:"version"`
	RepositoryID        int64                      `json:"repository_id"`
	Repository          string                     `json:"repository"`
	Harness             HarnessClientKind          `json:"harness"`
	TipSHA              string                     `json:"tip_sha"`
	MeasuredFromImageID Digest                     `json:"measured_from_image_id"`
	Class               ImageUpkeepRefusalClass    `json:"class"`
	Findings            []ImageUpkeepClauseFinding `json:"findings"`
}

func NewImageUpkeepRefusal(in ImageUpkeepRefusalInput) (ImageUpkeepRefusal, error) {
	refusal := ImageUpkeepRefusal{
		RepositoryID: in.RepositoryID, Repository: in.Repository, Harness: in.Harness,
		TipSHA: in.TipSHA, MeasuredFromImageID: in.MeasuredFromImageID, Class: in.Class,
		Findings:   append([]ImageUpkeepClauseFinding{}, in.Findings...),
		RecordedAt: in.RecordedAt,
	}
	slices.SortFunc(refusal.Findings, compareImageUpkeepFindings)
	refusal.Findings = slices.Compact(refusal.Findings)
	id, err := refusal.ComputeID()
	if err != nil {
		return ImageUpkeepRefusal{}, err
	}
	refusal.ID = id
	if err := refusal.Validate(); err != nil {
		return ImageUpkeepRefusal{}, err
	}
	return refusal, nil
}

func (r ImageUpkeepRefusal) Preimage() ([]byte, error) {
	findings := r.Findings
	if findings == nil {
		findings = []ImageUpkeepClauseFinding{}
	}
	body, err := json.Marshal(canonicalImageUpkeepRefusal{
		Version:      imageUpkeepRefusalEncodingVersion,
		RepositoryID: r.RepositoryID, Repository: r.Repository, Harness: r.Harness,
		TipSHA: r.TipSHA, MeasuredFromImageID: r.MeasuredFromImageID, Class: r.Class,
		Findings: findings,
	})
	if err != nil {
		return nil, fmt.Errorf("image upkeep refusal preimage: %w", err)
	}
	return body, nil
}

func (r ImageUpkeepRefusal) ComputeID() (Digest, error) {
	body, err := r.Preimage()
	if err != nil {
		return "", fmt.Errorf("image upkeep refusal id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (r ImageUpkeepRefusal) Validate() error {
	if r.RepositoryID <= 0 {
		return fmt.Errorf("image upkeep refusal repository_id %d: %w", r.RepositoryID, ErrNonPositive)
	}
	if !projectRepositoryPattern.MatchString(r.Repository) || strings.Contains(r.Repository, "..") {
		return fmt.Errorf("image upkeep refusal repository %q: %w", r.Repository, ErrImageUpkeepRefusalInvalid)
	}
	if !r.Harness.valid() {
		return fmt.Errorf("image upkeep refusal harness %q: %w", r.Harness, ErrInvalidHarnessClientKind)
	}
	if !projectCommitPattern.MatchString(r.TipSHA) {
		return fmt.Errorf("image upkeep refusal tip_sha %q: %w", r.TipSHA, ErrImageUpkeepRefusalInvalid)
	}
	if !contentaddr.Valid(string(r.MeasuredFromImageID)) {
		return fmt.Errorf("image upkeep refusal measured_from_image_id %q: %w",
			r.MeasuredFromImageID, ErrImageUpkeepRefusalInvalid)
	}
	if !r.Class.valid() {
		return fmt.Errorf("image upkeep refusal class %q: %w", r.Class, ErrInvalidImageUpkeepRefusalClass)
	}
	if len(r.Findings) == 0 && r.Class != ImageUpkeepRefusalHostFault {
		return fmt.Errorf("image upkeep refusal class %q names no clause: %w",
			r.Class, ErrImageUpkeepRefusalInvalid)
	}
	for index, finding := range r.Findings {
		if err := finding.validate(); err != nil {
			return fmt.Errorf("image upkeep refusal findings[%d]: %w", index, err)
		}
		if index > 0 && compareImageUpkeepFindings(r.Findings[index-1], finding) >= 0 {
			return fmt.Errorf("image upkeep refusal findings[%d] is out of canonical order or repeated: %w",
				index, ErrImageUpkeepRefusalInvalid)
		}
	}
	if r.RecordedAt.IsZero() {
		return fmt.Errorf("image upkeep refusal recorded_at: %w", ErrMissingTimestamp)
	}
	if r.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("image upkeep refusal recorded_at: %w", ErrTimestampNotUTC)
	}
	if !contentaddr.Valid(string(r.ID)) {
		return fmt.Errorf("image upkeep refusal id %q: %w", r.ID, ErrImageUpkeepRefusalInvalid)
	}
	computed, err := r.ComputeID()
	if err != nil {
		return err
	}
	if r.ID != computed {
		return fmt.Errorf("image upkeep refusal %s, content resolves to %s: %w",
			r.ID, computed, ErrImageUpkeepRefusalInconsistent)
	}
	return nil
}

type RepositoryTipObservation struct {
	RepositoryID int64     `json:"repository_id"`
	Repository   string    `json:"repository"`
	Branch       string    `json:"branch"`
	TipSHA       string    `json:"tip_sha"`
	ObservedAt   time.Time `json:"observed_at"`
	UpkeepTipSHA string    `json:"upkeep_tip_sha"`
}

func (o RepositoryTipObservation) Validate() error {
	if o.RepositoryID <= 0 {
		return fmt.Errorf("repository tip observation repository_id %d: %w", o.RepositoryID, ErrNonPositive)
	}
	if !projectRepositoryPattern.MatchString(o.Repository) || strings.Contains(o.Repository, "..") {
		return fmt.Errorf("repository tip observation repository %q: %w",
			o.Repository, ErrRepositoryTipObservationInvalid)
	}
	if o.Branch == "" || len(o.Branch) > maxRepositoryBranchBytes || !utf8.ValidString(o.Branch) ||
		strings.ContainsFunc(o.Branch, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("repository tip observation branch %q: %w", o.Branch, ErrRepositoryTipObservationInvalid)
	}
	if !projectCommitPattern.MatchString(o.TipSHA) {
		return fmt.Errorf("repository tip observation tip_sha %q: %w", o.TipSHA, ErrRepositoryTipObservationInvalid)
	}
	if o.UpkeepTipSHA != "" && !projectCommitPattern.MatchString(o.UpkeepTipSHA) {
		return fmt.Errorf("repository tip observation upkeep_tip_sha %q: %w",
			o.UpkeepTipSHA, ErrRepositoryTipObservationInvalid)
	}
	if o.ObservedAt.IsZero() {
		return fmt.Errorf("repository tip observation observed_at: %w", ErrMissingTimestamp)
	}
	if o.ObservedAt.Location() != time.UTC {
		return fmt.Errorf("repository tip observation observed_at: %w", ErrTimestampNotUTC)
	}
	return nil
}
