package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) checkAutomationBinding(ctx context.Context, o domain.AutomationOccurrence, successor string) error {
	if o.Landing == nil {
		return nil
	}
	b := o.Landing.Binding
	if b == nil {
		var bound bool
		if err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM work_unit_pr_bindings WHERE repository_id=? AND pr_number=?)`, o.Event.Scope.RepositoryID, o.Event.PR).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return domain.ErrAutomationDenied
		}
		return nil
	}
	decl, err := tx.GetWorkUnitDeclaration(ctx, b.UnitID)
	if err != nil {
		return err
	}
	binding, err := tx.EffectiveWorkUnitPRBinding(ctx, b.UnitID)
	if err != nil {
		return err
	}
	project, err := tx.GetProject(ctx, decl.ProjectID)
	if err != nil {
		return err
	}
	expected := *b
	if successor != "" && binding.HeadSHA == successor {
		expected.HeadSHA = successor
	}
	if successor != "" && binding.HeadSHA != expected.HeadSHA {
		slot, _, err := tx.RepairSlot(ctx, b.RepositoryID, b.PRNumber)
		if err != nil {
			return err
		}
		id, err := domain.AutomationDigest(o)
		if err != nil {
			return err
		}
		if slot.Consumed && slot.Occurrence == id {
			if err := tx.checkHandBackHead(ctx, *b, binding.HeadSHA); err != nil {
				return err
			}
			expected.HeadSHA = binding.HeadSHA
		}
	}
	if binding != expected || project.RepositoryID != o.Event.Scope.RepositoryID || !slices.Equal(decl.DeclaredPaths, o.Landing.DeclaredScope) {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (tx *InternalTx) BeginAutomation(ctx context.Context, o domain.AutomationOccurrence) (domain.Digest, error) {
	return tx.beginAutomation(ctx, o, "")
}

type landingPayload struct {
	domain.LandingArtifact
	ApprovedHead  string        `json:"approved_head,omitempty"`
	GrantEvidence domain.Digest `json:"grant_evidence,omitempty"`
}

func (tx *InternalTx) beginAutomation(ctx context.Context, o domain.AutomationOccurrence, grant domain.Digest) (domain.Digest, error) {
	if err := o.Validate(); err != nil {
		return "", err
	}
	raw := o.Event
	if grant != "" {
		raw.Approval = &domain.AutomationLabelEvent{ActorID: o.Event.Approval.ActorID}
	}
	observed, err := tx.canonicalAutomationEvent(ctx, raw)
	if err != nil {
		return "", err
	}
	if grant == "" {
		o.Event = observed
	}
	s := o.Event.Scope
	c, err := tx.CurrentAutomationControl(ctx, s)
	if err != nil {
		return "", err
	}
	p, err := tx.LastAutomationSnapshot(ctx, s)
	if err != nil {
		return "", err
	}
	pin, err := domain.AutomationDigest(p)
	if err != nil {
		return "", err
	}
	if !c.Enabled || c.Paused || !p.Matches(c) || pin != o.Snapshot {
		return "", domain.ErrAutomationDenied
	}
	if err := tx.checkGuidance(ctx, p); err != nil {
		return "", err
	}
	for _, grant := range p.Grants {
		if err := tx.checkAutomationRevocations(ctx, p, grant); err != nil {
			return "", err
		}
	}
	progress, err := tx.AutomationProgress(ctx, s)
	if err != nil {
		return "", err
	}
	if o.Event.Position <= progress.Cutoff || o.Event.Position > progress.Through || len(progress.Gaps) > 0 {
		return "", domain.ErrAutomationDenied
	}
	if err := tx.checkAutomationBinding(ctx, o, ""); err != nil {
		return "", err
	}
	id, err := domain.AutomationDigest(o)
	if err != nil {
		return "", err
	}
	event, err := domain.AutomationDigest(observed)
	if err != nil {
		return "", err
	}
	var landing, cleanup *string
	if o.Landing != nil {
		payload := landingPayload{LandingArtifact: *o.Landing, GrantEvidence: grant}
		if grant != "" {
			payload.ApprovedHead = o.Event.Approval.Head
		}
		slot, ok, err := tx.RepairSlot(ctx, s.RepositoryID, o.Event.PR)
		if err != nil {
			return "", err
		}
		if ok && (slot.Parked || slot.Occurrence != id) {
			if err := tx.retireSupersededPush(ctx, slot, o); err != nil {
				return "", err
			}
		}
		b, err := json.Marshal(payload)
		if err != nil {
			return "", err
		}
		landing = new(string(b))
	} else {
		b, err := json.Marshal(o.Cleanup)
		if err != nil {
			return "", err
		}
		cleanup = new(string(b))
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO automation_occurrences(id,event,snapshot,landing,cleanup,episode)
    VALUES(?1,?2,?3,?4,?5,
        (SELECT json_array(repository,role,pr,coalesce(merge_commit,event_id)) FROM automation_events WHERE id=?2)) ON CONFLICT(id) DO NOTHING`, id, event, pin, landing, cleanup)
	if err != nil {
		return "", err
	}
	return id, nil
}

const automationOccurrencesSQL = `SELECT o.id,e.body,o.snapshot,o.landing,o.cleanup FROM automation_occurrences o JOIN automation_events e ON e.id=o.event `

func scanAutomationOccurrence(row scanner) (domain.AutomationOccurrence, error) {
	var o domain.AutomationOccurrence
	var id domain.Digest
	var event, landing, cleanup []byte
	if err := row.Scan(&id, &event, &o.Snapshot, &landing, &cleanup); err != nil {
		return o, notFoundOr(err)
	}
	if err := json.Unmarshal(event, &o.Event); err != nil {
		return o, err
	}
	if landing != nil {
		var payload landingPayload
		if err := json.Unmarshal(landing, &payload); err != nil {
			return o, err
		}
		o.Landing = &payload.LandingArtifact
		if payload.GrantEvidence != "" {
			if o.Event.Approval == nil || o.Event.Approval.Head != "" {
				return o, ErrImmutableConflict
			}
			o.Event.Approval.Head = payload.ApprovedHead
		}
	} else if err := json.Unmarshal(cleanup, &o.Cleanup); err != nil {
		return o, err
	}
	actual, err := domain.AutomationDigest(o)
	if err != nil || actual != id {
		return o, ErrImmutableConflict
	}
	return o, o.Validate()
}

func (tx *ReadTx) AutomationOccurrence(ctx context.Context, id domain.Digest) (domain.AutomationOccurrence, error) {
	return scanAutomationOccurrence(tx.tx.QueryRowContext(ctx, automationOccurrencesSQL+"WHERE o.id=?", id))
}

func (tx *ReadTx) AutomationOccurrences(ctx context.Context, s domain.AutomationScope) ([]domain.AutomationOccurrence, error) {
	return queryAll(ctx, tx.tx, scanAutomationOccurrence, automationOccurrencesSQL+"WHERE e.project=? AND e.repository=? AND e.role=? ORDER BY e.position,e.event_id", s.Project, s.RepositoryID, s.Role)
}

func (tx *InternalTx) RecordAutomationAdvice(ctx context.Context, a domain.AutomationAdvice) error {
	return tx.insertAutomation(ctx, `INSERT INTO automation_advice
    (id,body,occurrence,call_id)
    VALUES(?1,?2,json_extract(?2,'$.occurrence'),json_extract(?2,'$.call_id'))
    ON CONFLICT(id) DO NOTHING`, a)
}

func (tx *ReadTx) AutomationAdvice(ctx context.Context, id domain.Digest) ([]domain.AutomationAdvice, error) {
	advice, err := queryAll(ctx, tx.tx, scanAutomation[domain.AutomationAdvice],
		`SELECT id,body FROM automation_advice
WHERE occurrence=? ORDER BY rowid`,
		id)
	if err != nil || len(advice) == 0 {
		return advice, err
	}
	attempts, err := tx.JudgmentAttempts(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, attempt := range attempts {
		if attempt.LateUsage == nil {
			continue
		}
		for i := range advice {
			if advice[i].CallID == attempt.ID {
				advice[i].Usage = *attempt.LateUsage
				break
			}
		}
	}
	return advice, nil
}

func (tx *ReadTx) LandingTransitions(ctx context.Context, id domain.Digest) ([]domain.LandingTransition, error) {
	return queryAll(ctx, tx.tx, scanAutomation[domain.LandingTransition],
		`SELECT id,body FROM automation_transitions
WHERE occurrence=? ORDER BY sequence`,
		id)
}

func (tx *InternalTx) AppendLandingTransition(ctx context.Context, t domain.LandingTransition) error {
	o, err := tx.AutomationOccurrence(ctx, t.Occurrence)
	if err != nil {
		return err
	}
	if o.Landing == nil {
		return domain.ErrAutomationDenied
	}
	history, err := tx.LandingTransitions(ctx, t.Occurrence)
	if err != nil {
		return err
	}
	head, handedBack := landingState(o, history)
	if t.Sequence != int64(len(history))+1 || t.Predecessor != head || t.Rework != (handedBack != nil) ||
		(handedBack != nil && t.HandBack != nil) {
		return ErrStaleWrite
	}
	return tx.insertAutomation(ctx, `INSERT INTO automation_transitions
    (id,body,occurrence,sequence)
    VALUES(?1,?2,
        json_extract(?2,'$.occurrence'),
        json_extract(?2,'$.sequence'))`, t)
}

func landingState(o domain.AutomationOccurrence, history []domain.LandingTransition) (string, *domain.LandingTransition) {
	head := o.Event.Approval.Head
	var handBack *domain.LandingTransition
	for _, t := range history {
		head = t.Head
		if t.HandBack != nil {
			handBack = &t
		}
	}
	return head, handBack
}

func retargetsChild(o domain.AutomationOccurrence, r domain.AutomationRetarget) bool {
	return r.Number != o.Event.PR && r.OldBaseRef == o.Cleanup.HeadRef && r.NewBaseRef == o.Event.Merge.BaseRef
}

func (tx *ReadTx) checkAutomationTarget(ctx context.Context, o domain.AutomationOccurrence, e domain.AutomationEffect) error {
	if e.Action.Role() != o.Event.Scope.Role {
		return domain.ErrAutomationDenied
	}
	if o.Cleanup != nil {
		if o.Cleanup.HeadRepositoryID != o.Event.Scope.RepositoryID && e.Action != domain.EditTracker {
			return domain.ErrAutomationDenied
		}
		ref := o.Cleanup.HeadRef
		if e.Action == domain.FastForwardLocalBase {
			ref = o.Event.Merge.BaseRef
		}
		if e.Head != o.Event.Merge.HeadSHA || (e.Branch != nil && *e.Branch != ref) ||
			(e.Maintenance != nil && !e.Maintenance.Matches(o)) || (e.Retarget != nil && !retargetsChild(o, *e.Retarget)) {
			return domain.ErrAutomationDenied
		}
		return nil
	}
	history, err := tx.LandingTransitions(ctx, e.Occurrence)
	if err != nil {
		return err
	}
	slot, ok, err := tx.RepairSlot(ctx, o.Event.Scope.RepositoryID, o.Event.PR)
	if err != nil || ok && (slot.Parked || slot.Occurrence != e.Occurrence || slot.Removal != "" && e.Action != domain.ClearRework) {
		return errors.Join(err, ErrStaleWrite)
	}
	head, handBack := landingState(o, history)
	targetHead := head
	switch e.Action {
	case domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework:
		if handBack == nil || (e.Report != nil && *e.Report != *handBack.HandBack) {
			return domain.ErrAutomationDenied
		}
		targetHead = handBack.Head
	case domain.ClearRework:
		if handBack == nil || !history[len(history)-1].Rework {
			return domain.ErrAutomationDenied
		}
	case domain.MergePR, domain.RetryCI, domain.UpdatePRRef:
		if handBack != nil || (e.Merge != nil && e.Merge.BaseRef != o.Landing.BaseRef) ||
			(e.Update != nil && e.Update.Ref != o.Landing.HeadRef) {
			return domain.ErrAutomationDenied
		}
	case domain.RemoveBranch, domain.RemoveCheckout, domain.PruneLocalRef, domain.FastForwardLocalBase, domain.EditTracker, domain.RetargetPR:
		return domain.ErrAutomationDenied
	}
	if targetHead != e.Head {
		return ErrStaleWrite
	}
	return tx.checkAutomationBinding(ctx, o, head)
}

func (tx *InternalTx) RecordAutomationEffect(ctx context.Context, e domain.AutomationEffect) error {
	return tx.prepareAutomationEffect(ctx, e, "")
}

func (tx *InternalTx) ReplaceAutomationEffect(ctx context.Context, e domain.AutomationEffect, previous domain.Digest) error {
	if previous == "" {
		return ErrStaleWrite
	}
	return tx.prepareAutomationEffect(ctx, e, previous)
}

func (tx *InternalTx) prepareAutomationEffect(ctx context.Context, e domain.AutomationEffect, previous domain.Digest) error {
	key, err := e.Key()
	if err != nil {
		return err
	}
	o, err := tx.AutomationOccurrence(ctx, e.Occurrence)
	if err != nil {
		return err
	}
	if err := tx.checkAutomationTarget(ctx, o, e); err != nil {
		return err
	}
	body, err := encode(e)
	if err != nil {
		return err
	}
	id, err := domain.AutomationDigest(e)
	if err != nil {
		return err
	}
	var current domain.Digest
	err = tx.tx.QueryRowContext(ctx, `SELECT payload FROM automation_obligations WHERE id=?`, key).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if current == id {
		return nil
	}
	if current != previous {
		return ErrStaleWrite
	}
	if previous != "" {
		history, err := tx.AutomationAttempts(ctx, key)
		if err != nil {
			return err
		}
		if len(history) > 0 {
			last := history[len(history)-1]
			if last.Receipt == nil || last.Receipt.Absence == nil {
				return ErrImmutableConflict
			}
		}
	}
	if _, err = tx.tx.ExecContext(ctx, `INSERT INTO automation_effects(id,obligation,body)
VALUES(?,?,?) ON CONFLICT(id) DO NOTHING`, id, key, body); err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(ctx, `INSERT INTO automation_obligations(id,payload,occurrence,action,host,checkout)
VALUES(?1,?2,json_extract(?3,'$.occurrence'),json_extract(?3,'$.action'),
    json_extract(?3,'$.host.id'),json_extract(?3,'$.host.checkout'))
ON CONFLICT(id) DO UPDATE SET payload=excluded.payload`, key, id, body)
	return err
}

func (tx *ReadTx) AutomationPayload(ctx context.Context, id domain.Digest) (domain.AutomationEffect, error) {
	return scanAutomation[domain.AutomationEffect](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM automation_effects WHERE id=?`, id))
}

func (tx *ReadTx) AutomationEffects(ctx context.Context, occurrence domain.Digest) ([]domain.AutomationEffect, error) {
	return queryAll(ctx, tx.tx, scanAutomation[domain.AutomationEffect],
		`SELECT e.id,e.body FROM automation_obligations o JOIN automation_effects e ON e.id=o.payload
WHERE o.occurrence=? ORDER BY o.rowid`,
		occurrence)
}

func (tx *ReadTx) AutomationEffect(ctx context.Context, key domain.Digest) (domain.AutomationEffect, error) {
	e, err := scanAutomation[domain.AutomationEffect](tx.tx.QueryRowContext(ctx,
		`SELECT e.id,e.body FROM automation_obligations o JOIN automation_effects e ON e.id=o.payload
WHERE o.id=?`,
		key))
	if err != nil {
		return e, err
	}
	actual, err := e.Key()
	if err != nil || actual != key {
		return e, errors.New("automation target changed")
	}
	return e, nil
}
