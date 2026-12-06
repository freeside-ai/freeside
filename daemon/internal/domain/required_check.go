package domain

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type RequiredCheckState string

const (
	RequiredCheckPending RequiredCheckState = "pending"
	RequiredCheckPassed  RequiredCheckState = "passed"
	RequiredCheckFailed  RequiredCheckState = "failed"
)

var AllRequiredCheckStates = []RequiredCheckState{
	RequiredCheckPending,
	RequiredCheckPassed,
	RequiredCheckFailed,
}

func (s RequiredCheckState) valid() bool {
	switch s {
	case RequiredCheckPending, RequiredCheckPassed, RequiredCheckFailed:
		return true
	default:
		return false
	}
}

type CheckFailureClass string

const (
	CheckFailureInfrastructure CheckFailureClass = "infrastructure"
	CheckFailureCode           CheckFailureClass = "code"
	CheckFailureOther          CheckFailureClass = "other"
)

var AllCheckFailureClasses = []CheckFailureClass{
	CheckFailureInfrastructure,
	CheckFailureCode,
	CheckFailureOther,
}

func (c CheckFailureClass) valid() bool {
	switch c {
	case CheckFailureInfrastructure, CheckFailureCode, CheckFailureOther:
		return true
	default:
		return false
	}
}

const (
	MaxRequiredCheckFailedJobs   = 10
	MaxRequiredCheckJobNameBytes = 200
	MaxRequiredCheckReruns       = 2
)

type RequiredCheck struct {
	State        RequiredCheckState `json:"state"`
	FailureClass *CheckFailureClass `json:"failure_class"`
	HeadSHA      string             `json:"head_sha"`
	FailedJobs   []string           `json:"failed_jobs"`
	Reruns       int                `json:"reruns"`
	ObservedAt   time.Time          `json:"observed_at"`
}

func (c RequiredCheck) Validate() error {
	if !c.State.valid() {
		return fmt.Errorf("required check state %q: %w", c.State, ErrInvalidRequiredCheck)
	}
	failed := c.State == RequiredCheckFailed
	if failed != (c.FailureClass != nil) {
		return fmt.Errorf("required check state %q with failure class set=%t: %w",
			c.State, c.FailureClass != nil, ErrInvalidRequiredCheck)
	}
	if c.FailureClass != nil && !c.FailureClass.valid() {
		return fmt.Errorf("required check failure class %q: %w", *c.FailureClass, ErrInvalidRequiredCheck)
	}
	if failed != (c.FailedJobs != nil) {
		return fmt.Errorf("required check state %q with failed jobs set=%t: %w",
			c.State, c.FailedJobs != nil, ErrInvalidRequiredCheck)
	}
	if c.FailedJobs != nil && len(c.FailedJobs) == 0 {
		return fmt.Errorf("required check failed_jobs: %w", ErrEmptyField)
	}
	if len(c.FailedJobs) > MaxRequiredCheckFailedJobs {
		return fmt.Errorf("required check names %d failed jobs, over %d: %w",
			len(c.FailedJobs), MaxRequiredCheckFailedJobs, ErrInvalidRequiredCheck)
	}
	for _, name := range c.FailedJobs {
		if err := validateRequiredCheckJobName(name); err != nil {
			return err
		}
	}
	if c.HeadSHA == "" {
		return fmt.Errorf("required check head_sha: %w", ErrEmptyField)
	}
	if c.Reruns < 0 || c.Reruns > MaxRequiredCheckReruns {
		return fmt.Errorf("required check reruns %d outside 0..%d: %w",
			c.Reruns, MaxRequiredCheckReruns, ErrInvalidRequiredCheck)
	}
	return requireUTC(c.ObservedAt, "required check observed_at")
}

func validateRequiredCheckJobName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("required check failed job name: %w", ErrEmptyField)
	case len(name) > MaxRequiredCheckJobNameBytes:
		return fmt.Errorf("required check failed job name of %d bytes, over %d: %w",
			len(name), MaxRequiredCheckJobNameBytes, ErrInvalidRequiredCheck)
	case !utf8.ValidString(name):
		return fmt.Errorf("required check failed job name is not valid UTF-8: %w", ErrInvalidRequiredCheck)
	case matchesCredentialRule(name):
		return fmt.Errorf("required check failed job name matches a credential rule: %w", ErrInvalidRequiredCheck)
	}
	return nil
}

func ScreenRequiredCheckJobName(name string) string {
	s := ScreenedName(strings.ToValidUTF8(name, "�"))
	if len(s) > MaxRequiredCheckJobNameBytes {
		cut := MaxRequiredCheckJobNameBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	if s == "" || matchesCredentialRule(s) {
		return redactedEvidence
	}
	return s
}

func (i AttentionItem) validateRequiredCheck() error {
	if i.RequiredCheck == nil {
		return nil
	}
	if i.Type != AttentionReadyForFinalReview {
		return fmt.Errorf("item %s type %q carries a required check: %w", i.ID, i.Type, ErrCardFactOutsideItem)
	}
	if err := i.RequiredCheck.Validate(); err != nil {
		return fmt.Errorf("item %s: %w", i.ID, err)
	}
	if i.RequiredCheck.HeadSHA != i.PRHeadSHA {
		return fmt.Errorf("item %s required check head %s is not the item's head %s: %w",
			i.ID, i.RequiredCheck.HeadSHA, i.PRHeadSHA, ErrCardFactInconsistent)
	}
	return nil
}
