package store

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) JudgmentOccurrence(ctx context.Context, id domain.Digest, policy domain.Digest) (domain.AutomationOccurrence, string, error) {
	var zero domain.AutomationOccurrence
	o, err := tx.AutomationOccurrence(ctx, id)
	if err != nil {
		return zero, "", err
	}
	p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return zero, "", err
	}
	if err := tx.guidanceAuthority(ctx, p); err != nil {
		return zero, "", err
	}
	guidance, err := tx.PinnedGuidance(ctx, id)
	if err != nil {
		return zero, "", err
	}
	for _, gid := range p.Grants {
		g, err := tx.AutomationGrant(ctx, gid)
		if err != nil {
			return zero, "", err
		}
		if g.Bounds.Policy != policy {
			return zero, "", domain.ErrAutomationDenied
		}
	}
	progress, err := tx.AutomationProgress(ctx, o.Event.Scope)
	if err != nil {
		return zero, "", err
	}
	if len(progress.Gaps) > 0 || o.Event.Position <= progress.Cutoff || o.Event.Position > progress.Through {
		return zero, "", domain.ErrAutomationDenied
	}
	if o.Landing != nil {
		events, err := tx.AutomationEvents(ctx, o.Event.Scope)
		if err != nil {
			return zero, "", err
		}
		for _, event := range events {
			if event.PR == o.Event.PR && event.ID != o.Event.ID && event.Position >= o.Event.Position {
				return zero, "", domain.ErrAutomationDenied
			}
		}
		history, err := tx.LandingTransitions(ctx, id)
		if err != nil {
			return zero, "", err
		}
		head, handback := landingState(o, history)
		if handback != nil {
			return zero, "", domain.ErrAutomationDenied
		}
		if err := tx.checkAutomationBinding(ctx, o, head); err != nil {
			return zero, "", err
		}
	}
	if guidance == nil {
		return o, "[]", nil
	}
	return o, string(guidance.Bytes), nil
}

type JudgmentAttempt struct {
	ID              domain.InvocationID
	Occurrence      domain.Digest
	Purpose         string
	Facts           domain.Digest
	Number          int
	Reserved        time.Time
	Ledger          string
	ReviewAuthority domain.Digest
	Reviewer        domain.AuthIdentityID
	Completed       bool
	Measured        bool
	LateUsage       *int64
}

const judgmentRows = `SELECT call_id,occurrence,purpose,facts,number,reserved_at,coalesce(ledger,''),coalesce(review_authority,''),coalesce(reviewer,''),completed,measured,late_usage FROM automation_judgments`

func scanJudgment(row scanner) (JudgmentAttempt, error) {
	var a JudgmentAttempt
	var at int64
	if err := row.Scan(&a.ID, &a.Occurrence, &a.Purpose, &a.Facts, &a.Number, &at, &a.Ledger, &a.ReviewAuthority, &a.Reviewer, &a.Completed, &a.Measured, &a.LateUsage); err != nil {
		return a, notFoundOr(err)
	}
	a.Measured = a.Measured || a.LateUsage != nil
	a.Reserved = time.Unix(0, at).UTC()
	if a.ID == "" || a.Purpose == "" || !contentaddr.Valid(string(a.Occurrence)) || !contentaddr.Valid(string(a.Facts)) || (a.Reviewer != "" && !contentaddr.Valid(string(a.ReviewAuthority))) {
		return a, domain.ErrAutomationDenied
	}
	return a, nil
}

func (tx *ReadTx) JudgmentAttempts(ctx context.Context, id domain.Digest) ([]JudgmentAttempt, error) {
	return queryAll(ctx, tx.tx, scanJudgment, judgmentRows+" WHERE occurrence=? ORDER BY rowid", id)
}

func (tx *ReadTx) JudgmentAdvice(ctx context.Context, id domain.InvocationID) (domain.AutomationAdvice, error) {
	return scanAutomation[domain.AutomationAdvice](tx.tx.QueryRowContext(ctx, "SELECT id,body FROM automation_advice WHERE call_id=?", id))
}

func (tx *InternalTx) RecordLateJudgmentUsage(ctx context.Context, id domain.InvocationID, ledger string, tokens int64) error {
	res, err := tx.tx.ExecContext(ctx, `UPDATE automation_judgments SET late_usage=? WHERE call_id=? AND ledger=? AND measured=0 AND (late_usage IS NULL OR late_usage=?)`, tokens, id, ledger, tokens)
	if err != nil {
		return err
	}
	return requireOneRow(res, ErrStaleWrite)
}

func (tx *InternalTx) ReserveJudgment(ctx context.Context, a JudgmentAttempt) error {
	_, err := tx.tx.ExecContext(ctx, `INSERT INTO automation_judgments(call_id,occurrence,purpose,facts,number,reserved_at) VALUES(?,?,?,?,?,?)`, a.ID, a.Occurrence, a.Purpose, a.Facts, a.Number, a.Reserved.UnixNano())
	return err
}

func (tx *InternalTx) BindJudgmentCall(ctx context.Context, id domain.InvocationID, ledger string) error {
	res, err := tx.tx.ExecContext(ctx, `UPDATE automation_judgments SET ledger=? WHERE call_id=? AND completed=0 AND ledger IS NULL AND reviewer IS NULL`, ledger, id)
	if err != nil {
		return err
	}
	return requireOneRow(res, ErrStaleWrite)
}

func (tx *WriteTx) BindJudgmentReview(ctx context.Context, a domain.ReviewAdmission, authority domain.Digest, proof CordonedReviewProof) error {
	if a.Validate() != nil || a.Automation == nil || !contentaddr.Valid(string(authority)) {
		return domain.ErrAutomationDenied
	}
	active, err := tx.ActiveJudgmentReview(ctx)
	if err != nil {
		return err
	}
	if active.ID != "" {
		return ErrStaleWrite
	}
	if err := tx.RequireReviewUsagePoolCapacity(ctx, a); err != nil {
		return err
	}
	if err := tx.RequireCordonedReviewPlace(ctx, a, proof); err != nil {
		return err
	}
	res, err := tx.tx.ExecContext(ctx, `UPDATE automation_judgments SET review_authority=?,reviewer=? WHERE call_id=? AND occurrence=? AND facts=? AND completed=0 AND ledger IS NULL AND reviewer IS NULL`, authority, a.AuthIdentityID, a.InvocationID, a.Automation.Occurrence, a.Automation.Facts)
	if err != nil {
		return err
	}
	return requireOneRow(res, ErrStaleWrite)
}

func (tx *InternalTx) CompleteJudgment(ctx context.Context, a domain.AutomationAdvice, measured bool) error {
	res, err := tx.tx.ExecContext(ctx, `UPDATE automation_judgments SET completed=1, measured=? WHERE call_id=? AND occurrence=? AND facts=? AND completed=0`, measured, a.CallID, a.Occurrence, a.Facts)
	if err != nil {
		return err
	}
	if err := requireOneRow(res, ErrStaleWrite); err != nil {
		return err
	}
	return tx.RecordAutomationAdvice(ctx, a)
}

func (tx *ReadTx) RequireJudgmentReview(ctx context.Context, id domain.InvocationID, authority domain.Digest) error {
	a, err := scanJudgment(tx.tx.QueryRowContext(ctx, judgmentRows+" WHERE call_id=?", id))
	if err != nil {
		return err
	}
	if a.Completed || a.Reviewer == "" || a.ReviewAuthority != authority {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (tx *ReadTx) ActiveJudgmentReview(ctx context.Context) (JudgmentAttempt, error) {
	a, err := scanJudgment(tx.tx.QueryRowContext(ctx, judgmentRows+` WHERE reviewer IS NOT NULL AND completed=0 AND NOT EXISTS (
 SELECT 1 FROM codex_review_outcomes WHERE invocation_id=automation_judgments.call_id AND state='ready')`))
	if errors.Is(err, ErrNotFound) {
		return JudgmentAttempt{}, nil
	}
	return a, err
}
