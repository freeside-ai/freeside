package domain

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type FindingLocation struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

func (l FindingLocation) Validate() error {
	if l.Path == "" {
		return fmt.Errorf("finding location path: %w", ErrEmptyField)
	}
	if l.StartLine == 0 && l.EndLine == 0 {
		return nil
	}
	if l.StartLine < 1 || l.EndLine < 1 {
		return fmt.Errorf("finding location range [%d,%d]: %w", l.StartLine, l.EndLine, ErrNonPositive)
	}
	if l.StartLine > l.EndLine {
		return fmt.Errorf("finding location range [%d,%d]: %w", l.StartLine, l.EndLine, ErrInvertedRange)
	}
	return nil
}

func (l FindingLocation) String() string {
	if l.StartLine == 0 && l.EndLine == 0 {
		return l.Path
	}
	if l.StartLine == l.EndLine {
		return fmt.Sprintf("%s:%d", l.Path, l.StartLine)
	}
	return fmt.Sprintf("%s:%d-%d", l.Path, l.StartLine, l.EndLine)
}

type ExternalFindingProvenance struct {
	Class             FindingProvenanceClass `json:"class"`
	Forge             ExternalReviewForge    `json:"forge"`
	ReviewerAccountID int64                  `json:"reviewer_account_id"`
	ReviewerLogin     string                 `json:"reviewer_login"`
	ThreadID          string                 `json:"thread_id"`
	RawSourceDigest   Digest                 `json:"raw_source_digest"`
	HeadSHA           string                 `json:"head_sha"`
}

const externalConversationThreadPrefix = "issue_comment/"

func (p ExternalFindingProvenance) OnConversationThread() bool {
	return IsExternalConversationThread(p.ThreadID)
}

func IsExternalConversationThread(thread string) bool {
	value, ok := strings.CutPrefix(thread, externalConversationThreadPrefix)
	id, err := strconv.ParseInt(value, 10, 64)
	return ok && err == nil && id > 0 && strconv.FormatInt(id, 10) == value
}

func ExternalFindingSource(forge ExternalReviewForge) string {
	return "external_" + string(forge)
}

const externalFindingIDVersion = "extv1"

func externalFindingID(runID RunID, p ExternalFindingProvenance) FindingID {
	identity := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%s\x00%s\x00%s",
		externalFindingIDVersion, runID, p.Forge, p.ReviewerAccountID, p.ThreadID, p.RawSourceDigest, p.HeadSHA)
	sum := sha256.Sum256([]byte(identity))
	return FindingID(fmt.Sprintf("external-%x", sum[:16]))
}

type ExternalFindingInput struct {
	RunID             RunID
	Forge             ExternalReviewForge
	ReviewerAccountID int64
	ReviewerLogin     string
	ThreadID          string
	HeadSHA           string
	Severity          FindingSeverity
	Location          *FindingLocation
	Message           string
	RawText           string
	CreatedAt         time.Time
}

func NewExternalFinding(in ExternalFindingInput) (Finding, error) {
	provenance := ExternalFindingProvenance{
		Class:             FindingProvenanceExternalUntrusted,
		Forge:             in.Forge,
		ReviewerAccountID: in.ReviewerAccountID,
		ReviewerLogin:     in.ReviewerLogin,
		ThreadID:          in.ThreadID,
		RawSourceDigest:   Digest(contentaddr.Sum([]byte(in.RawText))),
		HeadSHA:           in.HeadSHA,
	}
	var location *FindingLocation
	if in.Location != nil {
		location = new(*in.Location)
	}
	f := Finding{
		ID:        externalFindingID(in.RunID, provenance),
		RunID:     in.RunID,
		Source:    ExternalFindingSource(in.Forge),
		Severity:  in.Severity,
		Location:  location,
		Message:   in.Message,
		RawText:   in.RawText,
		CreatedAt: in.CreatedAt,
		External:  &provenance,
	}
	if err := f.Validate(); err != nil {
		return Finding{}, err
	}
	return f, nil
}

type Finding struct {
	ID        FindingID                  `json:"id"`
	RunID     RunID                      `json:"run_id"`
	Source    string                     `json:"source"`
	Severity  FindingSeverity            `json:"severity,omitempty"`
	Location  *FindingLocation           `json:"location"`
	Message   string                     `json:"message"`
	RawText   string                     `json:"raw_text"`
	CreatedAt time.Time                  `json:"created_at"`
	External  *ExternalFindingProvenance `json:"external,omitempty"`
}

func (f Finding) Validate() error { return f.validate(false) }

func (f Finding) ValidateForReview(a ReviewAdmission) error {
	if a.Automation != nil && (f.RunID != "" || f.External != nil || f.Location == nil) {
		return ErrParentKeyMismatch
	}
	return f.validate(a.Automation != nil)
}

func (f Finding) validate(occurrence bool) error {
	if f.ID == "" {
		return fmt.Errorf("finding id: %w", ErrEmptyID)
	}
	if f.RunID == "" && !occurrence {
		return fmt.Errorf("finding %s run_id: %w", f.ID, ErrEmptyID)
	}
	if f.Severity != "" && !f.Severity.valid() {
		return fmt.Errorf("finding %s severity %q: %w", f.ID, f.Severity, ErrInvalidFindingSeverity)
	}
	if f.Location != nil {
		if err := f.Location.Validate(); err != nil {
			return fmt.Errorf("finding %s: %w", f.ID, err)
		}
	}
	if f.CreatedAt.IsZero() {
		return fmt.Errorf("finding %s created_at: %w", f.ID, ErrMissingTimestamp)
	}
	if f.External == nil {
		for _, forge := range AllExternalReviewForges {
			if f.Source == ExternalFindingSource(forge) {
				return fmt.Errorf("finding %s source %q without external provenance: %w",
					f.ID, f.Source, ErrExternalFindingInconsistent)
			}
		}
		return nil
	}
	return f.validateExternal()
}

func (f Finding) validateExternal() error {
	p := *f.External
	if !p.Class.valid() {
		return fmt.Errorf("finding %s external class %q: %w", f.ID, p.Class, ErrInvalidFindingProvenanceClass)
	}
	if !p.Forge.valid() {
		return fmt.Errorf("finding %s external forge %q: %w", f.ID, p.Forge, ErrInvalidExternalReviewForge)
	}
	if p.ReviewerAccountID <= 0 {
		return fmt.Errorf("finding %s external reviewer_account_id %d: %w", f.ID, p.ReviewerAccountID, ErrNonPositive)
	}
	if err := validateExternalReviewerLogin(p.ReviewerLogin); err != nil {
		return fmt.Errorf("finding %s: %w", f.ID, err)
	}
	for _, required := range []struct{ name, value string }{
		{"thread_id", p.ThreadID}, {"head_sha", p.HeadSHA}, {"raw_text", f.RawText},
	} {
		if required.value == "" {
			return fmt.Errorf("finding %s external %s: %w", f.ID, required.name, ErrEmptyField)
		}
	}
	bounded := []struct{ name, value string }{
		{"reviewer_login", p.ReviewerLogin},
		{"thread_id", p.ThreadID},
		{"head_sha", p.HeadSHA},
		{"message", f.Message},
		{"raw_text", f.RawText},
	}
	if f.Location != nil {
		bounded = append(bounded, struct{ name, value string }{"location path", f.Location.Path})
	}
	for _, tv := range bounded {
		if err := nativeTextBounded(tv.value); err != nil {
			return fmt.Errorf("finding %s external %s: %w", f.ID, tv.name, err)
		}
	}
	if want := Digest(contentaddr.Sum([]byte(f.RawText))); p.RawSourceDigest != want {
		return fmt.Errorf("finding %s external raw_source_digest %q, raw text resolves to %q: %w",
			f.ID, p.RawSourceDigest, want, ErrExternalFindingInconsistent)
	}
	if want := ExternalFindingSource(p.Forge); f.Source != want {
		return fmt.Errorf("finding %s source %q, external forge requires %q: %w",
			f.ID, f.Source, want, ErrExternalFindingInconsistent)
	}
	if want := externalFindingID(f.RunID, p); f.ID != want {
		return fmt.Errorf("finding %s, external provenance resolves to %s: %w",
			f.ID, want, ErrExternalFindingInconsistent)
	}
	return nil
}

func findingsEqual(a, b []Finding) bool {
	return slices.EqualFunc(a, b, func(x, y Finding) bool {
		if !pointeesEqual(x.Location, y.Location) || !pointeesEqual(x.External, y.External) {
			return false
		}
		x.Location, y.Location = nil, nil
		x.External, y.External = nil, nil
		return x == y
	})
}

func pointeesEqual[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

type FindingFingerprint string

const findingFingerprintVersion = "fpv1"

func NormalizeFindingMessage(message string) string {
	return strings.Join(strings.Fields(message), " ")
}

func (f Finding) Fingerprint() (FindingFingerprint, error) {
	if f.Location == nil || f.Location.Path == "" {
		return "", fmt.Errorf("finding fingerprint: %w", ErrUnfingerprintableFinding)
	}
	message := NormalizeFindingMessage(f.Message)
	if message == "" {
		return "", fmt.Errorf("finding fingerprint: %w", ErrUnfingerprintableFinding)
	}
	identity := fmt.Sprintf("%s\x00%s\x00%s\x00%s",
		findingFingerprintVersion, f.Source, f.Location.Path, message)
	sum := sha256.Sum256([]byte(identity))
	return FindingFingerprint(fmt.Sprintf("%s-%x", findingFingerprintVersion, sum[:12])), nil
}

func FindingIdentityAbsent(prior Finding, current []Finding) (bool, error) {
	priorFP, err := prior.Fingerprint()
	if err != nil {
		return false, fmt.Errorf("prior finding: %w", err)
	}
	found := false
	for i, c := range current {
		currentFP, err := c.Fingerprint()
		if err != nil {
			return false, fmt.Errorf("current finding %d: %w", i, err)
		}
		if currentFP == priorFP {
			found = true
		}
	}
	return !found, nil
}

type Classification struct {
	FindingID   FindingID `json:"finding_id"`
	Version     int       `json:"version"`
	Materiality string    `json:"materiality"`
	Confidence  string    `json:"confidence"`
	Note        string    `json:"note"`
}

func (c Classification) Validate() error {
	if c.FindingID == "" {
		return fmt.Errorf("classification finding_id: %w", ErrEmptyID)
	}
	if c.Version < 1 {
		return fmt.Errorf("classification version %d: %w", c.Version, ErrNonPositive)
	}
	return nil
}

func (c Classification) Annotate(materiality, confidence, note string) Classification {
	c.Version++
	c.Materiality = materiality
	c.Confidence = confidence
	c.Note = note
	return c
}
