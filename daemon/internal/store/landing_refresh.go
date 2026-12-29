package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type landingPolicy struct {
	Bounds             domain.AutomationBounds
	Protected, Allowed []string
}

func (tx *InternalTx) PinLandingPolicy(ctx context.Context, p LandingProof) error {
	data, err := json.Marshal(landingPolicy{p.Bounds, p.Protected, p.Allowed})
	if err != nil {
		return err
	}
	_, _, err = tx.RecordInbox(ctx, "landing-policy/v1/"+string(p.Request.Occurrence), "landing-policy", data)
	return err
}

func (tx *ReadTx) judgmentContinuation(ctx context.Context, id domain.Digest, o domain.AutomationOccurrence, head string) error {
	s := o.Event.Scope
	r := ReadinessRequest{Occurrence: id, Scope: s, PR: o.Event.PR, Admission: ReadinessAdmission{Snapshot: o.Snapshot}}
	r.Facts.Head = head
	r.Facts.BaseBranch = strings.TrimPrefix(o.Landing.BaseRef, "refs/heads/")
	_, pushes, err := tx.retryReadiness(ctx, r)
	if err != nil || len(pushes) == 0 {
		return err
	}
	record, err := tx.GetInbox(ctx, "landing-policy/v1/"+string(id))
	if err != nil {
		return err
	}
	var pin landingPolicy
	if err = json.Unmarshal(record.Payload, &pin); err != nil {
		return err
	}
	trust, err := domain.AutomationDigest(pin.Protected)
	if err != nil || trust != pin.Bounds.Trust {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	events, err := tx.landingEvents(ctx, o)
	if err != nil {
		return err
	}
	return tx.CheckLandingContinuation(ctx, LandingProof{Request: r, Pushes: events, Bounds: pin.Bounds, Protected: pin.Protected, Allowed: pin.Allowed})
}

func (tx *ReadTx) landingEvents(ctx context.Context, o domain.AutomationOccurrence) ([]domain.AutomationEvent, error) {
	s := o.Event.Scope
	return queryAll(ctx, tx.tx, scanAutomation[domain.AutomationEvent],
		`SELECT id,body FROM automation_events WHERE repository=? AND role=? AND pr=? AND position>=?
AND NOT (project=? AND event_id=?) ORDER BY position,event_id`,
		s.RepositoryID, s.Role, o.Event.PR, o.Event.Position, s.Project, o.Event.ID)
}

func (tx *ReadTx) PreviousLandingStep(ctx context.Context, t domain.LandingTransition) (domain.LandingStep, error) {
	return scanAutomation[domain.LandingStep](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM landing_steps WHERE id=?`, t.TreeChanges))
}

func (tx *ReadTx) CheckLandingBinding(ctx context.Context, p LandingProof, since time.Time) error {
	o := p.Occurrence
	if o.Landing == nil {
		return domain.ErrAutomationDenied
	}
	artifact := *o.Landing
	o.Landing = &artifact
	if err := tx.bindLanding(ctx, &o, p, p.Request.Facts.Head, since); err != nil {
		return err
	}
	id, err := domain.AutomationDigest(o)
	if err != nil || id != p.Request.Occurrence {
		return errors.Join(err, ErrStaleWrite)
	}
	pin, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return err
	}
	if err = tx.admitReadiness(ctx, pin, p.Request.Admission); err != nil {
		return err
	}
	return tx.checkReadinessRevocations(ctx, id, o.Landing.Proof, p.GrantEvidence, p.Advice)
}
