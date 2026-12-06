package domain

import (
	"fmt"
	"slices"
	"time"
)

type IssueCommentPreDispatchSet struct {
	CommentIDs []int64   `json:"comment_ids"`
	BotUserID  int64     `json:"bot_user_id"`
	RecordedAt time.Time `json:"recorded_at"`
}

func (s IssueCommentPreDispatchSet) validate() error {
	if s.BotUserID <= 0 {
		return fmt.Errorf("issue comment pre-dispatch bot_user_id %d: %w", s.BotUserID, ErrNonPositive)
	}
	if s.CommentIDs == nil {
		return fmt.Errorf("issue comment pre-dispatch comment_ids absent: %w", ErrIssueCommentLedgerInconsistent)
	}
	for i, id := range s.CommentIDs {
		if id <= 0 {
			return fmt.Errorf("issue comment pre-dispatch comment id %d: %w", id, ErrNonPositive)
		}
		if i > 0 && s.CommentIDs[i-1] >= id {
			return fmt.Errorf("issue comment pre-dispatch comment ids are not strictly ascending: %w",
				ErrIssueCommentLedgerInconsistent)
		}
	}
	return validateFilingLedgerTime("comment pre-dispatch recorded_at", s.RecordedAt)
}

type IssueCommentAttemptResponse struct {
	Class      FollowUpFilingResponseClass `json:"class"`
	CommentID  *int64                      `json:"comment_id"`
	RecordedAt time.Time                   `json:"recorded_at"`
}

func (r IssueCommentAttemptResponse) validate() error {
	if !r.Class.valid() {
		return fmt.Errorf("issue comment response class %q: %w", r.Class, ErrIssueCommentLedgerInconsistent)
	}
	if (r.Class == FollowUpFilingResponseSuccess) != (r.CommentID != nil) {
		return fmt.Errorf("issue comment %s response comment id: %w", r.Class, ErrIssueCommentLedgerInconsistent)
	}
	if r.CommentID != nil && *r.CommentID <= 0 {
		return fmt.Errorf("issue comment response comment id %d: %w", *r.CommentID, ErrNonPositive)
	}
	return validateFilingLedgerTime("comment response recorded_at", r.RecordedAt)
}

type IssueCommentAttempt struct {
	Ordinal           int                          `json:"ordinal"`
	DispatchStartedAt time.Time                    `json:"dispatch_started_at"`
	Response          *IssueCommentAttemptResponse `json:"response"`
}

func (a IssueCommentAttempt) validate() error {
	if a.Ordinal < 1 {
		return fmt.Errorf("issue comment attempt ordinal %d: %w", a.Ordinal, ErrNonPositive)
	}
	if err := validateFilingLedgerTime("comment attempt dispatch_started_at", a.DispatchStartedAt); err != nil {
		return err
	}
	if a.Response == nil {
		return nil
	}
	return a.Response.validate()
}

func (a IssueCommentAttempt) class() FollowUpFilingResponseClass {
	if a.Response == nil {
		return FollowUpFilingResponseUnproven
	}
	return a.Response.Class
}

type IssueCommentIntent struct {
	InstanceID   ProposalInstanceID          `json:"instance_id"`
	RepositoryID int64                       `json:"repository_id"`
	IssueNumber  int                         `json:"issue_number"`
	OpenedAt     time.Time                   `json:"opened_at"`
	PreDispatch  *IssueCommentPreDispatchSet `json:"pre_dispatch"`
	Attempts     []IssueCommentAttempt       `json:"attempts"`
	Terminal     *FollowUpFilingTerminal     `json:"terminal"`
}

func NewIssueCommentIntent(
	instanceID ProposalInstanceID, repositoryID int64, issueNumber int, openedAt time.Time,
) (IssueCommentIntent, error) {
	intent := IssueCommentIntent{
		InstanceID: instanceID, RepositoryID: repositoryID, IssueNumber: issueNumber,
		OpenedAt: openedAt.UTC(), Attempts: []IssueCommentAttempt{},
	}
	return intent.validated()
}

func (i IssueCommentIntent) Validate() error {
	if i.InstanceID == "" {
		return fmt.Errorf("issue comment intent instance_id: %w", ErrEmptyID)
	}
	if i.RepositoryID <= 0 {
		return fmt.Errorf("issue comment intent repository_id %d: %w", i.RepositoryID, ErrNonPositive)
	}
	if i.IssueNumber <= 0 {
		return fmt.Errorf("issue comment intent issue_number %d: %w", i.IssueNumber, ErrNonPositive)
	}
	if err := validateFilingLedgerTime("comment intent opened_at", i.OpenedAt); err != nil {
		return err
	}
	if i.PreDispatch != nil {
		if err := i.PreDispatch.validate(); err != nil {
			return err
		}
	}
	if i.Attempts == nil {
		return fmt.Errorf("issue comment intent attempts absent: %w", ErrIssueCommentLedgerInconsistent)
	}
	if len(i.Attempts) > 0 && i.PreDispatch == nil {
		return fmt.Errorf("issue comment intent dispatched before its pre-dispatch set: %w",
			ErrIssueCommentLedgerInconsistent)
	}
	for index, attempt := range i.Attempts {
		if err := attempt.validate(); err != nil {
			return err
		}
		if attempt.Ordinal != index+1 {
			return fmt.Errorf("issue comment attempt ordinal %d at position %d: %w",
				attempt.Ordinal, index+1, ErrIssueCommentLedgerInconsistent)
		}
		if index < len(i.Attempts)-1 && attempt.class() != FollowUpFilingResponseTransientRejection {
			return fmt.Errorf("issue comment attempt %d follows a %s attempt: %w",
				attempt.Ordinal+1, attempt.class(), ErrIssueCommentLedgerInconsistent)
		}
		if attempt.class() != FollowUpFilingResponseSuccess {
			continue
		}
		if i.Terminal == nil || i.Terminal.Outcome != FollowUpFilingLedgered {
			return fmt.Errorf("issue comment success response without a ledgered outcome: %w",
				ErrIssueCommentLedgerInconsistent)
		}
		if i.sawBeforeDispatch(*attempt.Response.CommentID) {
			return fmt.Errorf("issue comment success response names pre-dispatch comment %d: %w",
				*attempt.Response.CommentID, ErrIssueCommentLedgerInconsistent)
		}
	}
	if i.Terminal == nil {
		return nil
	}
	if err := i.Terminal.validate(); err != nil {
		return err
	}
	if !i.outcomeSupported(*i.Terminal) {
		return fmt.Errorf("issue comment %s outcome is not supported by the intent's attempts: %w",
			i.Terminal.Outcome, ErrIssueCommentLedgerInconsistent)
	}
	return nil
}

func (i IssueCommentIntent) Outstanding() bool { return i.Terminal == nil }

func (i IssueCommentIntent) MayHaveCreated() bool {
	if i.Terminal != nil && i.Terminal.Outcome != FollowUpFilingRefused {
		return true
	}
	return slices.ContainsFunc(i.Attempts, func(attempt IssueCommentAttempt) bool {
		return !rejectedBeforeCreation(attempt.class())
	})
}

func (i IssueCommentIntent) RecordPreDispatch(
	commentIDs []int64, botUserID int64, at time.Time,
) (IssueCommentIntent, error) {
	if i.Terminal != nil {
		return IssueCommentIntent{}, ErrIssueCommentIntentResolved
	}
	if i.PreDispatch != nil || len(i.Attempts) > 0 {
		return IssueCommentIntent{}, ErrIssueCommentPreDispatchFixed
	}
	ids := append([]int64{}, commentIDs...)
	slices.Sort(ids)
	next := i
	next.PreDispatch = &IssueCommentPreDispatchSet{
		CommentIDs: slices.Compact(ids), BotUserID: botUserID, RecordedAt: at.UTC(),
	}
	return next.validated()
}

func (i IssueCommentIntent) StartAttempt(at time.Time) (IssueCommentIntent, error) {
	if i.Terminal != nil {
		return IssueCommentIntent{}, ErrIssueCommentIntentResolved
	}
	if i.PreDispatch == nil {
		return IssueCommentIntent{}, ErrIssueCommentPreDispatchMissing
	}
	if last := i.lastAttempt(); last != nil && last.class() != FollowUpFilingResponseTransientRejection {
		return IssueCommentIntent{}, fmt.Errorf("last attempt is %s: %w", last.class(), ErrIssueCommentCreateUnproven)
	}
	next := i
	next.Attempts = append(slices.Clone(i.Attempts), IssueCommentAttempt{
		Ordinal: len(i.Attempts) + 1, DispatchStartedAt: at.UTC(),
	})
	return next.validated()
}

func (i IssueCommentIntent) RecordResponse(
	class FollowUpFilingResponseClass, at time.Time,
) (IssueCommentIntent, error) {
	if !class.valid() || class == FollowUpFilingResponseSuccess {
		return IssueCommentIntent{}, fmt.Errorf("issue comment response class %q: %w",
			class, ErrIssueCommentLedgerInconsistent)
	}
	responded, err := i.respond(IssueCommentAttemptResponse{Class: class, RecordedAt: at.UTC()})
	if err != nil {
		return IssueCommentIntent{}, err
	}
	return responded.validated()
}

func (i IssueCommentIntent) LedgerSuccess(commentID int64, at time.Time) (IssueCommentIntent, error) {
	responded, err := i.respond(IssueCommentAttemptResponse{
		Class: FollowUpFilingResponseSuccess, CommentID: &commentID, RecordedAt: at.UTC(),
	})
	if err != nil {
		return IssueCommentIntent{}, err
	}
	if i.sawBeforeDispatch(commentID) {
		return IssueCommentIntent{}, fmt.Errorf("success response names pre-dispatch comment %d: %w",
			commentID, ErrIssueCommentLedgerInconsistent)
	}
	return responded.resolve(FollowUpFilingTerminal{Outcome: FollowUpFilingLedgered, ResolvedAt: at.UTC()})
}

func (i IssueCommentIntent) Adopt(
	commentID int64, issueAmbiguous bool, at time.Time,
) (IssueCommentIntent, error) {
	if i.Terminal != nil {
		return IssueCommentIntent{}, ErrIssueCommentIntentResolved
	}
	if commentID <= 0 {
		return IssueCommentIntent{}, fmt.Errorf("adopted comment id %d: %w", commentID, ErrNonPositive)
	}
	if len(i.Attempts) == 0 {
		return IssueCommentIntent{}, fmt.Errorf("no attempt was dispatched: %w", ErrIssueCommentAdoptionRefused)
	}
	if i.sawBeforeDispatch(commentID) {
		return IssueCommentIntent{}, fmt.Errorf("comment %d is in the pre-dispatch set: %w",
			commentID, ErrIssueCommentAdoptionRefused)
	}
	if issueAmbiguous {
		return IssueCommentIntent{}, fmt.Errorf("issue %d holds an ambiguous comment outcome: %w",
			i.IssueNumber, ErrIssueCommentAdoptionRefused)
	}
	return i.resolve(FollowUpFilingTerminal{Outcome: FollowUpFilingLedgered, ResolvedAt: at.UTC()})
}

func (i IssueCommentIntent) Refuse(reason FollowUpFilingRefusalReason, at time.Time) (IssueCommentIntent, error) {
	return i.resolve(FollowUpFilingTerminal{Outcome: FollowUpFilingRefused, Reason: &reason, ResolvedAt: at.UTC()})
}

func (i IssueCommentIntent) RecordAmbiguous(at time.Time) (IssueCommentIntent, error) {
	return i.resolve(FollowUpFilingTerminal{Outcome: FollowUpFilingAmbiguous, ResolvedAt: at.UTC()})
}

func (i IssueCommentIntent) respond(response IssueCommentAttemptResponse) (IssueCommentIntent, error) {
	if i.Terminal != nil {
		return IssueCommentIntent{}, ErrIssueCommentIntentResolved
	}
	last := i.lastAttempt()
	if last == nil || last.Response != nil {
		return IssueCommentIntent{}, ErrIssueCommentResponseConflict
	}
	if err := response.validate(); err != nil {
		return IssueCommentIntent{}, err
	}
	next := i
	next.Attempts = slices.Clone(i.Attempts)
	next.Attempts[len(next.Attempts)-1].Response = &response
	return next, nil
}

func (i IssueCommentIntent) resolve(terminal FollowUpFilingTerminal) (IssueCommentIntent, error) {
	if i.Terminal != nil {
		return IssueCommentIntent{}, ErrIssueCommentIntentResolved
	}
	if err := terminal.validate(); err != nil {
		return IssueCommentIntent{}, err
	}
	if !i.outcomeSupported(terminal) {
		return IssueCommentIntent{}, fmt.Errorf("%s outcome: %w", terminal.Outcome, ErrIssueCommentOutcomeRefused)
	}
	next := i
	next.Terminal = &terminal
	return next.validated()
}

func (i IssueCommentIntent) outcomeSupported(terminal FollowUpFilingTerminal) bool {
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

func (i IssueCommentIntent) lastAttempt() *IssueCommentAttempt {
	if len(i.Attempts) == 0 {
		return nil
	}
	return &i.Attempts[len(i.Attempts)-1]
}

func (i IssueCommentIntent) sawBeforeDispatch(commentID int64) bool {
	return i.PreDispatch != nil && slices.Contains(i.PreDispatch.CommentIDs, commentID)
}

func (i IssueCommentIntent) validated() (IssueCommentIntent, error) {
	if err := i.Validate(); err != nil {
		return IssueCommentIntent{}, err
	}
	return i, nil
}

type PostedIssueComment struct {
	InstanceID   ProposalInstanceID `json:"instance_id"`
	RepositoryID int64              `json:"repository_id"`
	IssueNumber  int                `json:"issue_number"`
	CommentID    int64              `json:"comment_id"`
	LedgeredAt   time.Time          `json:"ledgered_at"`
}

func (p PostedIssueComment) Validate() error {
	if p.InstanceID == "" {
		return fmt.Errorf("posted issue comment instance_id: %w", ErrEmptyID)
	}
	if p.RepositoryID <= 0 || p.IssueNumber <= 0 || p.CommentID <= 0 {
		return fmt.Errorf("posted issue comment repository %d issue %d comment %d: %w",
			p.RepositoryID, p.IssueNumber, p.CommentID, ErrNonPositive)
	}
	return validateFilingLedgerTime("posted comment ledgered_at", p.LedgeredAt)
}

func (p PostedIssueComment) BackedBy(intent IssueCommentIntent) error {
	if intent.InstanceID != p.InstanceID || intent.RepositoryID != p.RepositoryID ||
		intent.IssueNumber != p.IssueNumber {
		return fmt.Errorf("posted issue comment %d names another intent: %w",
			p.CommentID, ErrIssueCommentLedgerInconsistent)
	}
	if intent.Terminal == nil || intent.Terminal.Outcome != FollowUpFilingLedgered {
		return fmt.Errorf("posted issue comment %d has no ledgered intent: %w",
			p.CommentID, ErrIssueCommentLedgerInconsistent)
	}
	last := intent.lastAttempt()
	if last == nil {
		return fmt.Errorf("posted issue comment %d has no attempt: %w", p.CommentID, ErrIssueCommentLedgerInconsistent)
	}
	if last.class() == FollowUpFilingResponseSuccess {
		if *last.Response.CommentID != p.CommentID {
			return fmt.Errorf("posted issue comment %d is not the comment the success response named: %w",
				p.CommentID, ErrIssueCommentLedgerInconsistent)
		}
		return nil
	}
	if intent.sawBeforeDispatch(p.CommentID) {
		return fmt.Errorf("posted issue comment %d is in the pre-dispatch set: %w",
			p.CommentID, ErrIssueCommentLedgerInconsistent)
	}
	return nil
}
