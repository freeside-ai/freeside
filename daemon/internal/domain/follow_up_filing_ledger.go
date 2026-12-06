package domain

import (
	"fmt"
	"slices"
	"time"
)

type FollowUpFilingPreDispatchSet struct {
	IssueNumbers []int     `json:"issue_numbers"`
	BotUserID    *int64    `json:"bot_user_id"`
	RecordedAt   time.Time `json:"recorded_at"`
}

func (s FollowUpFilingPreDispatchSet) validate() error {
	if s.BotUserID != nil && *s.BotUserID <= 0 {
		return fmt.Errorf("follow-up filing pre-dispatch bot_user_id %d: %w", *s.BotUserID, ErrNonPositive)
	}
	if s.IssueNumbers == nil {
		return fmt.Errorf("follow-up filing pre-dispatch issue_numbers absent: %w", ErrFollowUpFilingLedgerInconsistent)
	}
	for i, number := range s.IssueNumbers {
		if number <= 0 {
			return fmt.Errorf("follow-up filing pre-dispatch issue number %d: %w", number, ErrNonPositive)
		}
		if i > 0 && s.IssueNumbers[i-1] >= number {
			return fmt.Errorf("follow-up filing pre-dispatch issue numbers are not strictly ascending: %w",
				ErrFollowUpFilingLedgerInconsistent)
		}
	}
	return validateFilingLedgerTime("pre-dispatch recorded_at", s.RecordedAt)
}

type FollowUpFilingAttemptResponse struct {
	Class       FollowUpFilingResponseClass `json:"class"`
	IssueNumber *int                        `json:"issue_number"`
	RecordedAt  time.Time                   `json:"recorded_at"`
}

func (r FollowUpFilingAttemptResponse) validate() error {
	if !r.Class.valid() {
		return fmt.Errorf("follow-up filing response class %q: %w", r.Class, ErrFollowUpFilingLedgerInconsistent)
	}
	if (r.Class == FollowUpFilingResponseSuccess) != (r.IssueNumber != nil) {
		return fmt.Errorf("follow-up filing %s response issue number: %w", r.Class, ErrFollowUpFilingLedgerInconsistent)
	}
	if r.IssueNumber != nil && *r.IssueNumber <= 0 {
		return fmt.Errorf("follow-up filing response issue number %d: %w", *r.IssueNumber, ErrNonPositive)
	}
	return validateFilingLedgerTime("response recorded_at", r.RecordedAt)
}

type FollowUpFilingAttempt struct {
	Ordinal           int                            `json:"ordinal"`
	DispatchStartedAt time.Time                      `json:"dispatch_started_at"`
	Response          *FollowUpFilingAttemptResponse `json:"response"`
}

func (a FollowUpFilingAttempt) validate() error {
	if a.Ordinal < 1 {
		return fmt.Errorf("follow-up filing attempt ordinal %d: %w", a.Ordinal, ErrNonPositive)
	}
	if err := validateFilingLedgerTime("attempt dispatch_started_at", a.DispatchStartedAt); err != nil {
		return err
	}
	if a.Response == nil {
		return nil
	}
	return a.Response.validate()
}

func (a FollowUpFilingAttempt) class() FollowUpFilingResponseClass {
	if a.Response == nil {
		return FollowUpFilingResponseUnproven
	}
	return a.Response.Class
}

type FollowUpFilingTerminal struct {
	Outcome    FollowUpFilingOutcome        `json:"outcome"`
	Reason     *FollowUpFilingRefusalReason `json:"reason"`
	ResolvedAt time.Time                    `json:"resolved_at"`
}

func (t FollowUpFilingTerminal) validate() error {
	if !t.Outcome.valid() {
		return fmt.Errorf("follow-up filing outcome %q: %w", t.Outcome, ErrFollowUpFilingLedgerInconsistent)
	}
	if (t.Outcome == FollowUpFilingRefused) != (t.Reason != nil) {
		return fmt.Errorf("follow-up filing %s outcome reason: %w", t.Outcome, ErrFollowUpFilingLedgerInconsistent)
	}
	if t.Reason != nil && !t.Reason.valid() {
		return fmt.Errorf("follow-up filing refusal reason %q: %w", *t.Reason, ErrFollowUpFilingLedgerInconsistent)
	}
	return validateFilingLedgerTime("outcome resolved_at", t.ResolvedAt)
}

type FollowUpFilingIntent struct {
	InstanceID   ProposalInstanceID            `json:"instance_id"`
	RepositoryID int64                         `json:"repository_id"`
	OpenedAt     time.Time                     `json:"opened_at"`
	PreDispatch  *FollowUpFilingPreDispatchSet `json:"pre_dispatch"`
	Attempts     []FollowUpFilingAttempt       `json:"attempts"`
	Terminal     *FollowUpFilingTerminal       `json:"terminal"`
}

func NewFollowUpFilingIntent(
	instanceID ProposalInstanceID, repositoryID int64, openedAt time.Time,
) (FollowUpFilingIntent, error) {
	intent := FollowUpFilingIntent{
		InstanceID: instanceID, RepositoryID: repositoryID, OpenedAt: openedAt.UTC(),
		Attempts: []FollowUpFilingAttempt{},
	}
	if err := intent.Validate(); err != nil {
		return FollowUpFilingIntent{}, err
	}
	return intent, nil
}

func (i FollowUpFilingIntent) Validate() error {
	if i.InstanceID == "" {
		return fmt.Errorf("follow-up filing intent instance_id: %w", ErrEmptyID)
	}
	if i.RepositoryID <= 0 {
		return fmt.Errorf("follow-up filing intent repository_id %d: %w", i.RepositoryID, ErrNonPositive)
	}
	if err := validateFilingLedgerTime("intent opened_at", i.OpenedAt); err != nil {
		return err
	}
	if i.PreDispatch != nil {
		if err := i.PreDispatch.validate(); err != nil {
			return err
		}
	}
	if i.Attempts == nil {
		return fmt.Errorf("follow-up filing intent attempts absent: %w", ErrFollowUpFilingLedgerInconsistent)
	}
	if len(i.Attempts) > 0 && i.PreDispatch == nil {
		return fmt.Errorf("follow-up filing intent dispatched before its pre-dispatch set: %w",
			ErrFollowUpFilingLedgerInconsistent)
	}
	for index, attempt := range i.Attempts {
		if err := attempt.validate(); err != nil {
			return err
		}
		if attempt.Ordinal != index+1 {
			return fmt.Errorf("follow-up filing attempt ordinal %d at position %d: %w",
				attempt.Ordinal, index+1, ErrFollowUpFilingLedgerInconsistent)
		}
		if index < len(i.Attempts)-1 && attempt.class() != FollowUpFilingResponseTransientRejection {
			return fmt.Errorf("follow-up filing attempt %d follows a %s attempt: %w",
				attempt.Ordinal+1, attempt.class(), ErrFollowUpFilingLedgerInconsistent)
		}
		if attempt.class() != FollowUpFilingResponseSuccess {
			continue
		}
		if i.Terminal == nil || i.Terminal.Outcome != FollowUpFilingLedgered {
			return fmt.Errorf("follow-up filing success response without a ledgered outcome: %w",
				ErrFollowUpFilingLedgerInconsistent)
		}
		if i.sawBeforeDispatch(*attempt.Response.IssueNumber) {
			return fmt.Errorf("follow-up filing success response names pre-dispatch issue %d: %w",
				*attempt.Response.IssueNumber, ErrFollowUpFilingLedgerInconsistent)
		}
	}
	if i.Terminal == nil {
		return nil
	}
	if err := i.Terminal.validate(); err != nil {
		return err
	}
	if !i.outcomeSupported(*i.Terminal) {
		return fmt.Errorf("follow-up filing %s outcome is not supported by the intent's attempts: %w",
			i.Terminal.Outcome, ErrFollowUpFilingLedgerInconsistent)
	}
	return nil
}

func (i FollowUpFilingIntent) Outstanding() bool { return i.Terminal == nil }

func (i FollowUpFilingIntent) MayHaveCreated() bool {
	if i.Terminal != nil && i.Terminal.Outcome != FollowUpFilingRefused {
		return true
	}
	return slices.ContainsFunc(i.Attempts, func(attempt FollowUpFilingAttempt) bool {
		return !rejectedBeforeCreation(attempt.class())
	})
}

func (i FollowUpFilingIntent) RecordPreDispatch(
	issueNumbers []int, botUserID int64, at time.Time,
) (FollowUpFilingIntent, error) {
	if i.Terminal != nil {
		return FollowUpFilingIntent{}, ErrFollowUpFilingIntentResolved
	}
	if i.PreDispatch != nil || len(i.Attempts) > 0 {
		return FollowUpFilingIntent{}, ErrFollowUpFilingPreDispatchFixed
	}
	numbers := append([]int{}, issueNumbers...)
	slices.Sort(numbers)
	next := i
	next.PreDispatch = &FollowUpFilingPreDispatchSet{
		IssueNumbers: slices.Compact(numbers), BotUserID: &botUserID, RecordedAt: at.UTC(),
	}
	return next.validated()
}

func (i FollowUpFilingIntent) StartAttempt(at time.Time) (FollowUpFilingIntent, error) {
	if i.Terminal != nil {
		return FollowUpFilingIntent{}, ErrFollowUpFilingIntentResolved
	}
	if i.PreDispatch == nil {
		return FollowUpFilingIntent{}, ErrFollowUpFilingPreDispatchMissing
	}
	if i.PreDispatch.BotUserID == nil {
		return FollowUpFilingIntent{}, ErrFollowUpFilingIdentityMissing
	}
	if last := i.lastAttempt(); last != nil && last.class() != FollowUpFilingResponseTransientRejection {
		return FollowUpFilingIntent{}, fmt.Errorf("last attempt is %s: %w", last.class(), ErrFollowUpFilingCreateUnproven)
	}
	next := i
	next.Attempts = append(slices.Clone(i.Attempts), FollowUpFilingAttempt{
		Ordinal: len(i.Attempts) + 1, DispatchStartedAt: at.UTC(),
	})
	return next.validated()
}

func (i FollowUpFilingIntent) RecordResponse(
	class FollowUpFilingResponseClass, at time.Time,
) (FollowUpFilingIntent, error) {
	if !class.valid() || class == FollowUpFilingResponseSuccess {
		return FollowUpFilingIntent{}, fmt.Errorf("follow-up filing response class %q: %w",
			class, ErrFollowUpFilingLedgerInconsistent)
	}
	responded, err := i.respond(FollowUpFilingAttemptResponse{Class: class, RecordedAt: at.UTC()})
	if err != nil {
		return FollowUpFilingIntent{}, err
	}
	return responded.validated()
}

func (i FollowUpFilingIntent) LedgerSuccess(issueNumber int, at time.Time) (FollowUpFilingIntent, error) {
	responded, err := i.respond(FollowUpFilingAttemptResponse{
		Class: FollowUpFilingResponseSuccess, IssueNumber: &issueNumber, RecordedAt: at.UTC(),
	})
	if err != nil {
		return FollowUpFilingIntent{}, err
	}
	if i.sawBeforeDispatch(issueNumber) {
		return FollowUpFilingIntent{}, fmt.Errorf("success response names pre-dispatch issue %d: %w",
			issueNumber, ErrFollowUpFilingLedgerInconsistent)
	}
	return responded.resolve(FollowUpFilingTerminal{Outcome: FollowUpFilingLedgered, ResolvedAt: at.UTC()})
}

func (i FollowUpFilingIntent) Adopt(
	issueNumber int, repositoryAmbiguous bool, at time.Time,
) (FollowUpFilingIntent, error) {
	if i.Terminal != nil {
		return FollowUpFilingIntent{}, ErrFollowUpFilingIntentResolved
	}
	if issueNumber <= 0 {
		return FollowUpFilingIntent{}, fmt.Errorf("adopted issue number %d: %w", issueNumber, ErrNonPositive)
	}
	if len(i.Attempts) == 0 {
		return FollowUpFilingIntent{}, fmt.Errorf("no attempt was dispatched: %w", ErrFollowUpFilingAdoptionRefused)
	}
	if i.sawBeforeDispatch(issueNumber) {
		return FollowUpFilingIntent{}, fmt.Errorf("issue %d is in the pre-dispatch set: %w",
			issueNumber, ErrFollowUpFilingAdoptionRefused)
	}
	if repositoryAmbiguous {
		return FollowUpFilingIntent{}, fmt.Errorf("repository %d holds an ambiguous filing outcome: %w",
			i.RepositoryID, ErrFollowUpFilingAdoptionRefused)
	}
	return i.resolve(FollowUpFilingTerminal{Outcome: FollowUpFilingLedgered, ResolvedAt: at.UTC()})
}

func (i FollowUpFilingIntent) Refuse(reason FollowUpFilingRefusalReason, at time.Time) (FollowUpFilingIntent, error) {
	return i.resolve(FollowUpFilingTerminal{Outcome: FollowUpFilingRefused, Reason: &reason, ResolvedAt: at.UTC()})
}

func (i FollowUpFilingIntent) RecordAmbiguous(at time.Time) (FollowUpFilingIntent, error) {
	return i.resolve(FollowUpFilingTerminal{Outcome: FollowUpFilingAmbiguous, ResolvedAt: at.UTC()})
}

func (i FollowUpFilingIntent) respond(response FollowUpFilingAttemptResponse) (FollowUpFilingIntent, error) {
	if i.Terminal != nil {
		return FollowUpFilingIntent{}, ErrFollowUpFilingIntentResolved
	}
	last := i.lastAttempt()
	if last == nil || last.Response != nil {
		return FollowUpFilingIntent{}, ErrFollowUpFilingResponseConflict
	}
	next := i
	next.Attempts = slices.Clone(i.Attempts)
	next.Attempts[len(next.Attempts)-1].Response = &response
	if err := response.validate(); err != nil {
		return FollowUpFilingIntent{}, err
	}
	return next, nil
}

func (i FollowUpFilingIntent) resolve(terminal FollowUpFilingTerminal) (FollowUpFilingIntent, error) {
	if i.Terminal != nil {
		return FollowUpFilingIntent{}, ErrFollowUpFilingIntentResolved
	}
	if err := terminal.validate(); err != nil {
		return FollowUpFilingIntent{}, err
	}
	if !i.outcomeSupported(terminal) {
		return FollowUpFilingIntent{}, fmt.Errorf("%s outcome: %w", terminal.Outcome, ErrFollowUpFilingOutcomeRefused)
	}
	next := i
	next.Terminal = &terminal
	return next.validated()
}

func (i FollowUpFilingIntent) outcomeSupported(terminal FollowUpFilingTerminal) bool {
	last := i.lastAttempt()
	switch terminal.Outcome {
	case FollowUpFilingLedgered, FollowUpFilingAmbiguous:
		return last != nil
	case FollowUpFilingRefused:
		switch *terminal.Reason {
		case FollowUpFilingRefusalDefiniteRejection:
			return last != nil && last.class() == FollowUpFilingResponseDefiniteRejection
		case FollowUpFilingRefusalRetryBoundSpent:
			return last != nil && last.class() == FollowUpFilingResponseTransientRejection
		case FollowUpFilingRefusalPreconditionFailed:
			return last == nil || rejectedBeforeCreation(last.class())
		}
	}
	return false
}

func (i FollowUpFilingIntent) lastAttempt() *FollowUpFilingAttempt {
	if len(i.Attempts) == 0 {
		return nil
	}
	return &i.Attempts[len(i.Attempts)-1]
}

func (i FollowUpFilingIntent) sawBeforeDispatch(issueNumber int) bool {
	return i.PreDispatch != nil && slices.Contains(i.PreDispatch.IssueNumbers, issueNumber)
}

func (i FollowUpFilingIntent) validated() (FollowUpFilingIntent, error) {
	if err := i.Validate(); err != nil {
		return FollowUpFilingIntent{}, err
	}
	return i, nil
}

func rejectedBeforeCreation(class FollowUpFilingResponseClass) bool {
	return class == FollowUpFilingResponseTransientRejection || class == FollowUpFilingResponseDefiniteRejection
}

type FollowUpFilingOrigin struct {
	ProjectID ProjectID `json:"project_id"`
	RunID     RunID     `json:"run_id"`
}

type FiledFollowUpIssue struct {
	InstanceID   ProposalInstanceID   `json:"instance_id"`
	RepositoryID int64                `json:"repository_id"`
	IssueNumber  int                  `json:"issue_number"`
	Origin       FollowUpFilingOrigin `json:"origin"`
	LedgeredAt   time.Time            `json:"ledgered_at"`
}

func (f FiledFollowUpIssue) Validate() error {
	if f.InstanceID == "" {
		return fmt.Errorf("filed follow-up issue instance_id: %w", ErrEmptyID)
	}
	if f.RepositoryID <= 0 {
		return fmt.Errorf("filed follow-up issue repository_id %d: %w", f.RepositoryID, ErrNonPositive)
	}
	if f.IssueNumber <= 0 {
		return fmt.Errorf("filed follow-up issue issue_number %d: %w", f.IssueNumber, ErrNonPositive)
	}
	if f.Origin.ProjectID == "" || f.Origin.RunID == "" {
		return fmt.Errorf("filed follow-up issue origin: %w", ErrEmptyID)
	}
	return validateFilingLedgerTime("filed issue ledgered_at", f.LedgeredAt)
}

func (f FiledFollowUpIssue) BackedBy(intent FollowUpFilingIntent) error {
	if intent.InstanceID != f.InstanceID || intent.RepositoryID != f.RepositoryID {
		return fmt.Errorf("filed follow-up issue %d names another intent: %w",
			f.IssueNumber, ErrFollowUpFilingLedgerInconsistent)
	}
	if intent.Terminal == nil || intent.Terminal.Outcome != FollowUpFilingLedgered {
		return fmt.Errorf("filed follow-up issue %d has no ledgered intent: %w",
			f.IssueNumber, ErrFollowUpFilingLedgerInconsistent)
	}
	last := intent.lastAttempt()
	if last == nil {
		return fmt.Errorf("filed follow-up issue %d has no attempt: %w",
			f.IssueNumber, ErrFollowUpFilingLedgerInconsistent)
	}
	if last.class() == FollowUpFilingResponseSuccess {
		if *last.Response.IssueNumber != f.IssueNumber {
			return fmt.Errorf("filed follow-up issue %d is not the issue the success response named: %w",
				f.IssueNumber, ErrFollowUpFilingLedgerInconsistent)
		}
		return nil
	}
	if intent.sawBeforeDispatch(f.IssueNumber) {
		return fmt.Errorf("filed follow-up issue %d is in the pre-dispatch set: %w",
			f.IssueNumber, ErrFollowUpFilingLedgerInconsistent)
	}
	return nil
}

func validateFilingLedgerTime(field string, t time.Time) error {
	if t.IsZero() {
		return fmt.Errorf("follow-up filing %s: %w", field, ErrMissingTimestamp)
	}
	if t.Location() != time.UTC {
		return fmt.Errorf("follow-up filing %s: %w", field, ErrTimestampNotUTC)
	}
	return nil
}
