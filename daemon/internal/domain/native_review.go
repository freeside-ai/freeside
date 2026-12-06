package domain

import (
	"fmt"
	"time"
	"unicode/utf8"
)

const MaxNativeReviewTextBytes = 1 << 16

type NativeReviewProvider string

const NativeReviewCodexGitHub NativeReviewProvider = "codex_github"

var AllNativeReviewProviders = []NativeReviewProvider{NativeReviewCodexGitHub}

func (p NativeReviewProvider) valid() bool {
	switch p {
	case NativeReviewCodexGitHub:
		return true
	default:
		return false
	}
}

type NativeReviewKind string

const (
	NativeReviewFindings  NativeReviewKind = "findings_review"
	NativeReviewCleanPass NativeReviewKind = "clean_pass_signal"
)

var AllNativeReviewKinds = []NativeReviewKind{NativeReviewFindings, NativeReviewCleanPass}

func (k NativeReviewKind) valid() bool {
	switch k {
	case NativeReviewFindings, NativeReviewCleanPass:
		return true
	default:
		return false
	}
}

type NativeReviewObservation struct {
	Repo            string               `json:"repo"`
	RepositoryID    int64                `json:"repository_id"`
	PRNumber        int                  `json:"pr_number"`
	Provider        NativeReviewProvider `json:"provider"`
	Kind            NativeReviewKind     `json:"kind"`
	NativeID        int64                `json:"native_id"`
	AuthorLogin     string               `json:"author_login"`
	ReviewCommitSHA string               `json:"review_commit_sha,omitempty"`
	ReviewState     string               `json:"review_state,omitempty"`
	BindingHeadSHA  string               `json:"binding_head_sha"`
	SubmittedAt     time.Time            `json:"submitted_at"`
	ObservedAt      time.Time            `json:"observed_at"`
	Findings        []Finding            `json:"findings,omitempty"`
}

func (o NativeReviewObservation) Validate() error {
	if o.Repo == "" {
		return fmt.Errorf("native review observation repo: %w", ErrEmptyField)
	}
	if o.RepositoryID <= 0 {
		return fmt.Errorf("native review observation repository_id %d: %w", o.RepositoryID, ErrNonPositive)
	}
	if o.PRNumber <= 0 {
		return fmt.Errorf("native review observation pr_number %d: %w", o.PRNumber, ErrNonPositive)
	}
	if !o.Provider.valid() {
		return fmt.Errorf("native review observation provider %q: %w", o.Provider, ErrInvalidNativeReviewProvider)
	}
	if !o.Kind.valid() {
		return fmt.Errorf("native review observation kind %q: %w", o.Kind, ErrInvalidNativeReviewKind)
	}
	if o.NativeID <= 0 {
		return fmt.Errorf("native review observation native_id %d: %w", o.NativeID, ErrNonPositive)
	}
	if o.AuthorLogin == "" {
		return fmt.Errorf("native review observation author_login: %w", ErrEmptyField)
	}
	if o.BindingHeadSHA == "" {
		return fmt.Errorf("native review observation binding_head_sha: %w", ErrEmptyField)
	}
	if err := nativeTextBounded(o.AuthorLogin); err != nil {
		return fmt.Errorf("native review observation author_login: %w", err)
	}
	if err := nativeTextBounded(o.ReviewCommitSHA); err != nil {
		return fmt.Errorf("native review observation review_commit_sha: %w", err)
	}
	if err := nativeTextBounded(o.ReviewState); err != nil {
		return fmt.Errorf("native review observation review_state: %w", err)
	}
	if err := o.validateKindConsistency(); err != nil {
		return err
	}
	if o.SubmittedAt.IsZero() {
		return fmt.Errorf("native review observation submitted_at: %w", ErrMissingTimestamp)
	}
	if o.SubmittedAt.Location() != time.UTC {
		return fmt.Errorf("native review observation submitted_at: %w", ErrTimestampNotUTC)
	}
	if o.ObservedAt.IsZero() {
		return fmt.Errorf("native review observation observed_at: %w", ErrMissingTimestamp)
	}
	if o.ObservedAt.Location() != time.UTC {
		return fmt.Errorf("native review observation observed_at: %w", ErrTimestampNotUTC)
	}
	for _, f := range o.Findings {
		if err := f.Validate(); err != nil {
			return fmt.Errorf("native review observation finding: %w", err)
		}
		if f.External != nil {
			return fmt.Errorf("native review observation finding %s: %w", f.ID, ErrExternalFindingQuarantined)
		}
		if f.Source != string(o.Provider) {
			return fmt.Errorf("native review observation finding %s source %q: %w",
				f.ID, f.Source, ErrNativeReviewInconsistent)
		}
		for _, tv := range []struct{ name, value string }{
			{"message", f.Message}, {"raw_text", f.RawText},
		} {
			if err := nativeTextBounded(tv.value); err != nil {
				return fmt.Errorf("native review observation finding %s %s: %w", f.ID, tv.name, err)
			}
		}
		if f.Location != nil {
			if err := nativeTextBounded(f.Location.Path); err != nil {
				return fmt.Errorf("native review observation finding %s location path: %w", f.ID, err)
			}
		}
	}
	return nil
}

func nativeTextBounded(s string) error {
	if !utf8.ValidString(s) {
		return ErrNativeReviewTextNotUTF8
	}
	if len(s) > MaxNativeReviewTextBytes {
		return ErrNativeReviewTextTooLarge
	}
	return nil
}

func (o NativeReviewObservation) validateKindConsistency() error {
	switch o.Kind {
	case NativeReviewFindings:
		if o.ReviewCommitSHA == "" {
			return fmt.Errorf("native review observation %s review_commit_sha: %w",
				o.Kind, ErrEmptyField)
		}
		if o.ReviewState == "" {
			return fmt.Errorf("native review observation %s review_state: %w",
				o.Kind, ErrEmptyField)
		}
	case NativeReviewCleanPass:
		if o.ReviewCommitSHA != "" {
			return fmt.Errorf("native review observation %s carries review_commit_sha %q: %w",
				o.Kind, o.ReviewCommitSHA, ErrNativeReviewInconsistent)
		}
		if o.ReviewState != "" {
			return fmt.Errorf("native review observation %s carries review_state %q: %w",
				o.Kind, o.ReviewState, ErrNativeReviewInconsistent)
		}
		if len(o.Findings) > 0 {
			return fmt.Errorf("native review observation %s carries %d findings: %w",
				o.Kind, len(o.Findings), ErrNativeReviewInconsistent)
		}
	}
	return nil
}

func (o NativeReviewObservation) MaterialChangeFrom(prev NativeReviewObservation) bool {
	if o.Repo != prev.Repo || o.RepositoryID != prev.RepositoryID ||
		o.PRNumber != prev.PRNumber || o.Provider != prev.Provider ||
		o.Kind != prev.Kind || o.NativeID != prev.NativeID ||
		o.AuthorLogin != prev.AuthorLogin || o.ReviewCommitSHA != prev.ReviewCommitSHA ||
		o.ReviewState != prev.ReviewState ||
		o.BindingHeadSHA != prev.BindingHeadSHA || !o.SubmittedAt.Equal(prev.SubmittedAt) {
		return true
	}
	return !findingsEqual(o.Findings, prev.Findings)
}
