package store

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func scanAutomation[T validator](row scanner) (T, error) {
	var zero T
	var id domain.Digest
	var body []byte
	if err := row.Scan(&id, &body); err != nil {
		return zero, notFoundOr(err)
	}
	if domain.Digest(contentaddr.Sum(body)) != id {
		return zero, ErrImmutableConflict
	}
	return decode[T](body)
}

func (tx *InternalTx) insertAutomation(ctx context.Context, query string, v validator) error {
	body, err := encode(v)
	if err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(ctx, query, contentaddr.Sum([]byte(body)), body)
	return err
}

func (tx *ReadTx) checkAutomationProject(ctx context.Context, s domain.AutomationScope) error {
	if err := s.Validate(); err != nil {
		return err
	}
	p, err := tx.GetProject(ctx, s.Project)
	if err != nil {
		return err
	}
	if p.RepositoryID != s.RepositoryID {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (tx *ReadTx) AutomationControl(ctx context.Context, s domain.AutomationScope) (domain.AutomationControl, error) {
	if err := tx.checkAutomationProject(ctx, s); err != nil {
		return domain.AutomationControl{}, err
	}
	c, err := scanAutomation[domain.AutomationControl](tx.tx.QueryRowContext(ctx,
		`SELECT id, body FROM automation_controls
WHERE project=? AND role=? ORDER BY revision DESC LIMIT 1`,
		s.Project, s.Role))
	if errors.Is(err, ErrNotFound) {
		return domain.AutomationControl{}, nil
	}
	return c, err
}

func (tx *ReadTx) AutomationControlHistory(ctx context.Context, s domain.AutomationScope) ([]domain.AutomationControl, error) {
	if err := tx.checkAutomationProject(ctx, s); err != nil {
		return nil, err
	}
	return queryAll(ctx, tx.tx, scanAutomation[domain.AutomationControl],
		`SELECT id,body FROM automation_controls
WHERE project=? AND role=? ORDER BY revision`,
		s.Project, s.Role)
}

func (tx *ReadTx) LatestAutomationControl(ctx context.Context, repositoryID int64, role domain.AutomationRole) (domain.AutomationControl, error) {
	return scanAutomation[domain.AutomationControl](tx.tx.QueryRowContext(ctx,
		`SELECT id,body FROM automation_controls WHERE repository=? AND role=?
ORDER BY generation DESC,revision DESC LIMIT 1`, repositoryID, role))
}

func (tx *ReadTx) CurrentAutomationControl(ctx context.Context, s domain.AutomationScope) (domain.AutomationControl, error) {
	c, err := tx.LatestAutomationControl(ctx, s.RepositoryID, s.Role)
	if err == nil && c.Designation.Scope != s {
		return domain.AutomationControl{}, domain.ErrAutomationDenied
	}
	return c, err
}

func (tx *ReadTx) AutomationScopes(ctx context.Context) ([]domain.AutomationScope, error) {
	return queryAll(ctx, tx.tx, func(row scanner) (domain.AutomationScope, error) {
		var s domain.AutomationScope
		err := row.Scan(&s.Project, &s.RepositoryID, &s.Role)
		return s, err
	}, `SELECT DISTINCT project,repository,role FROM automation_controls`)
}

func (tx *InternalTx) SetAutomationControl(ctx context.Context, c domain.AutomationControl) error {
	old, err := tx.AutomationControl(ctx, c.Designation.Scope)
	if err != nil {
		return err
	}
	if c.Revision <= 0 || c.Revision-1 != old.Revision {
		return ErrStaleWrite
	}
	s := c.Designation.Scope
	holder, err := tx.LatestAutomationControl(ctx, s.RepositoryID, s.Role)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if holder.Revision != 0 && c.Designation != holder.Designation && (c.Designation.Generation <= holder.Designation.Generation ||
		c.Transfer == nil || (holder.Enabled && !holder.Paused)) {
		return domain.ErrAutomationDenied
	}
	return tx.insertAutomation(ctx, `INSERT INTO automation_controls
    (id,body,project,repository,generation,role,revision)
    VALUES(?1,?2,
        json_extract(?2,'$.designation.scope.project'),
        json_extract(?2,'$.designation.scope.repository_id'),
        json_extract(?2,'$.designation.generation'),
        json_extract(?2,'$.designation.scope.role'),
        json_extract(?2,'$.revision'))`, c)
}

func (tx *ReadTx) AutomationGrant(ctx context.Context, id domain.AutomationGrantID) (domain.AutomationGrant, error) {
	return scanAutomation[domain.AutomationGrant](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM automation_grants WHERE id=?`, id))
}

func (tx *InternalTx) RecordAutomationGrant(ctx context.Context, g domain.AutomationGrant) error {
	c, err := tx.AutomationControl(ctx, g.Holder.Scope)
	if err != nil {
		return err
	}
	if c.Designation != g.Holder {
		return domain.ErrAutomationDenied
	}
	return tx.insertAutomation(ctx, `INSERT INTO automation_grants(id,body) VALUES (?,?) ON CONFLICT(id) DO NOTHING`, g)
}

func (tx *ReadTx) LastAutomationSnapshot(ctx context.Context, s domain.AutomationScope) (domain.AutomationSnapshot, error) {
	return scanAutomation[domain.AutomationSnapshot](tx.tx.QueryRowContext(ctx,
		`SELECT id,body FROM automation_snapshots
WHERE project=? AND repository=? AND role=? ORDER BY revision DESC LIMIT 1`,
		s.Project, s.RepositoryID, s.Role))
}

func (tx *ReadTx) AutomationSnapshot(ctx context.Context, id domain.Digest) (domain.AutomationSnapshot, error) {
	return scanAutomation[domain.AutomationSnapshot](tx.tx.QueryRowContext(ctx,
		`SELECT id,body FROM automation_snapshots
WHERE id=?`,
		id))
}

func (tx *InternalTx) AcceptAutomationSnapshot(ctx context.Context, p domain.AutomationSnapshot) error {
	if p.Guidance != nil {
		return domain.ErrAutomationDenied
	}
	return tx.acceptAutomationSnapshot(ctx, p)
}

func (tx *InternalTx) acceptAutomationSnapshot(ctx context.Context, p domain.AutomationSnapshot) error {
	s := p.Holder.Scope
	c, err := tx.AutomationControl(ctx, s)
	if err != nil {
		return err
	}
	if !p.Matches(c) {
		return domain.ErrAutomationDenied
	}
	prev, err := tx.LastAutomationSnapshot(ctx, s)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if p.Revision <= 0 || p.Revision-1 != prev.Revision {
		return ErrStaleWrite
	}
	for _, id := range p.Grants {
		g, err := tx.AutomationGrant(ctx, id)
		if err != nil {
			return err
		}
		if !p.Includes(g) {
			return domain.ErrAutomationDenied
		}
		if err := tx.checkAutomationRevocations(ctx, p, id); err != nil {
			return err
		}
	}
	return tx.insertAutomation(ctx, `INSERT INTO automation_snapshots
    (id,body,project,repository,role,revision)
    VALUES(?1,?2,
        json_extract(?2,'$.holder.scope.project'),
        json_extract(?2,'$.holder.scope.repository_id'),
        json_extract(?2,'$.holder.scope.role'),
        json_extract(?2,'$.revision'))`, p)
}

func (tx *InternalTx) RevokeAutomation(ctx context.Context, subject, evidence domain.Digest, at time.Time) error {
	if !contentaddr.Valid(string(subject)) || !contentaddr.Valid(string(evidence)) ||
		at.IsZero() || at.Location() != time.UTC || at.Year() < 1 || at.Year() > 9999 {
		return domain.ErrAutomationDenied
	}
	_, err := tx.tx.ExecContext(ctx, `INSERT INTO automation_revocations(subject,evidence,revoked_at) VALUES(?,?,?) ON CONFLICT(subject) DO NOTHING`, subject, evidence, formatTime(at))
	return err
}

func (tx *ReadTx) AutomationRevoked(ctx context.Context, subject domain.Digest) (bool, error) {
	var revoked bool
	err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_revocations WHERE subject=?)`, subject).Scan(&revoked)
	return revoked, err
}

func (tx *ReadTx) checkAutomationRevocations(ctx context.Context, p domain.AutomationSnapshot, grant domain.AutomationGrantID) error {
	if err := tx.CheckAutomationSnapshotRevocations(ctx, p); err != nil {
		return err
	}
	revoked, err := tx.AutomationRevoked(ctx, domain.Digest(grant))
	if revoked {
		return domain.ErrAutomationDenied
	}
	return err
}

func (tx *ReadTx) CheckAutomationSnapshotRevocations(ctx context.Context, p domain.AutomationSnapshot) error {
	holder, err := domain.AutomationDigest(p.Holder)
	if err != nil {
		return err
	}
	pin, err := domain.AutomationDigest(p)
	if err != nil {
		return err
	}
	subjects := []domain.Digest{holder, pin, p.Build, p.Lineage, p.Evaluator, p.Facts, p.Capabilities}
	if p.Guidance != nil {
		source, err := domain.AutomationDigest(p.Guidance.Source)
		if err != nil {
			return err
		}
		subjects = append(subjects, source, p.Guidance.Source.VersionPolicy, p.Guidance.Digest)
	}
	for _, d := range subjects {
		revoked, err := tx.AutomationRevoked(ctx, d)
		if err != nil {
			return err
		}
		if revoked {
			return domain.ErrAutomationDenied
		}
	}
	return nil
}

func (tx *ReadTx) AutomationProgress(ctx context.Context, s domain.AutomationScope) (domain.AutomationProgress, error) {
	p, err := scanAutomation[domain.AutomationProgress](tx.tx.QueryRowContext(ctx,
		`SELECT id,body FROM automation_progress
WHERE project=? AND repository=? AND role=? ORDER BY revision DESC LIMIT 1`,
		s.Project, s.RepositoryID, s.Role))
	if errors.Is(err, ErrNotFound) {
		return domain.AutomationProgress{Scope: s}, nil
	}
	return p, err
}

func (tx *InternalTx) ObserveAutomation(ctx context.Context, e domain.AutomationEvent, p *domain.AutomationProgress) error {
	s := e.Scope
	if err := tx.checkAutomationProject(ctx, s); err != nil {
		return err
	}
	if p != nil && (p.Scope != s || p.Through < e.Position) {
		return ErrStaleWrite
	}
	if p != nil {
		if err := tx.checkAutomationProgress(ctx, *p); err != nil {
			return err
		}
	}
	if err := tx.recordAutomationEvent(ctx, e); err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	return tx.saveAutomationProgress(ctx, *p)
}

func (tx *ReadTx) AutomationEvent(ctx context.Context, s domain.AutomationScope, id string) (domain.AutomationEvent, error) {
	return scanAutomation[domain.AutomationEvent](tx.tx.QueryRowContext(ctx,
		`SELECT id,body FROM automation_events WHERE repository=? AND role=? AND event_id=? AND project=?`,
		s.RepositoryID, s.Role, id, s.Project))
}

func (tx *ReadTx) canonicalAutomationEvent(ctx context.Context, e domain.AutomationEvent) (domain.AutomationEvent, error) {
	if err := e.Validate(); err != nil {
		return domain.AutomationEvent{}, err
	}
	old, err := tx.AutomationEvent(ctx, e.Scope, e.ID)
	if err != nil {
		return domain.AutomationEvent{}, err
	}
	if old.Merge != nil && e.Merge != nil && !e.Merge.MaterialChangeFrom(*old.Merge) {
		e.Merge = old.Merge
	}
	if !reflect.DeepEqual(old, e) {
		return domain.AutomationEvent{}, ErrImmutableConflict
	}
	return old, nil
}

func (tx *InternalTx) recordAutomationEvent(ctx context.Context, e domain.AutomationEvent) error {
	if _, err := tx.canonicalAutomationEvent(ctx, e); !errors.Is(err, ErrNotFound) {
		return err
	}
	return tx.insertAutomation(ctx, `INSERT INTO automation_events
    (id,body,project,repository,role,event_id,pr,position,merge_commit)
    VALUES(?1,?2,
        json_extract(?2,'$.scope.project'),
        json_extract(?2,'$.scope.repository_id'),
        json_extract(?2,'$.scope.role'),
        json_extract(?2,'$.id'),
        json_extract(?2,'$.pr'),
        json_extract(?2,'$.position'),
        json_extract(?2,'$.merge.merge_commit_sha'))`, e)
}

func (tx *InternalTx) AdvanceAutomationProgress(ctx context.Context, p domain.AutomationProgress) error {
	if err := tx.checkAutomationProject(ctx, p.Scope); err != nil {
		return err
	}
	if err := tx.checkAutomationProgress(ctx, p); err != nil {
		return err
	}
	return tx.saveAutomationProgress(ctx, p)
}

func (tx *ReadTx) checkAutomationProgress(ctx context.Context, p domain.AutomationProgress) error {
	if err := p.Validate(); err != nil {
		return err
	}
	prev, err := tx.AutomationProgress(ctx, p.Scope)
	if err != nil {
		return err
	}
	if p.Revision-1 != prev.Revision || p.Through < prev.Through || (prev.Revision > 0 && p.Cutoff != prev.Cutoff) {
		return ErrStaleWrite
	}
	return nil
}

func (tx *InternalTx) saveAutomationProgress(ctx context.Context, p domain.AutomationProgress) error {
	return tx.writeProgress(ctx, landingProgress{AutomationProgress: p})
}

func (tx *InternalTx) writeProgress(ctx context.Context, p landingProgress) error {
	return tx.insertAutomation(ctx, `INSERT INTO automation_progress
    (id,body,project,repository,role,revision)
    VALUES(?1,?2,
        json_extract(?2,'$.scope.project'),
        json_extract(?2,'$.scope.repository_id'),
        json_extract(?2,'$.scope.role'),
        json_extract(?2,'$.revision'))`, p)
}

func (tx *ReadTx) AutomationEvents(ctx context.Context, s domain.AutomationScope) ([]domain.AutomationEvent, error) {
	return queryAll(ctx, tx.tx, scanAutomation[domain.AutomationEvent],
		`SELECT id,body FROM automation_events
WHERE project=? AND repository=? AND role=? ORDER BY position,event_id`,
		s.Project, s.RepositoryID, s.Role)
}

func (tx *InternalTx) RaiseAutomationHold(ctx context.Context, h domain.AutomationHold) error {
	if err := tx.checkAutomationProject(ctx, h.Scope); err != nil {
		return err
	}
	return tx.insertAutomation(ctx, `INSERT INTO automation_holds
    (id,body,project,repository,role)
    VALUES(?1,?2,
        json_extract(?2,'$.scope.project'),
        json_extract(?2,'$.scope.repository_id'),
        json_extract(?2,'$.scope.role')) ON CONFLICT(id) DO NOTHING`, h)
}

func (tx *InternalTx) DismissAutomationNotice(ctx context.Context, id domain.Digest) error {
	_, err := tx.tx.ExecContext(ctx, `INSERT INTO automation_dismissals(notice) VALUES(?) ON CONFLICT(notice) DO NOTHING`, id)
	return err
}

type AutomationNotice struct {
	Hold      domain.AutomationHold `json:"hold"`
	Dismissed bool                  `json:"dismissed"`
}

func (tx *ReadTx) AutomationHolds(ctx context.Context, s domain.AutomationScope) ([]AutomationNotice, error) {
	return queryAll(ctx, tx.tx, func(row scanner) (AutomationNotice, error) {
		var n AutomationNotice
		var body []byte
		if err := row.Scan(&body, &n.Dismissed); err != nil {
			return n, err
		}
		h, err := decode[domain.AutomationHold](body)
		n.Hold = h
		return n, err
	},
		`SELECT h.body,d.notice IS NOT NULL FROM automation_holds h LEFT JOIN automation_dismissals d ON d.notice=h.id
WHERE project=? AND repository=? AND role=? AND NOT EXISTS (
 SELECT 1 FROM landing_confirmations c WHERE c.decision=json_extract(h.body,'$.evidence') AND json_extract(h.body,'$.action')=?
) ORDER BY h.rowid`,
		s.Project, s.RepositoryID, s.Role, domain.ClearRework)
}

type AutomationRevocation struct {
	Subject  domain.Digest
	Evidence domain.Digest
	At       time.Time
}

func (tx *ReadTx) AutomationRevocations(ctx context.Context) ([]AutomationRevocation, error) {
	return queryAll(ctx, tx.tx, func(row scanner) (AutomationRevocation, error) {
		var r AutomationRevocation
		var stamp string
		if err := row.Scan(&r.Subject, &r.Evidence, &stamp); err != nil {
			return r, err
		}
		at, err := parseTime(stamp)
		if err != nil {
			return r, err
		}
		if !contentaddr.Valid(string(r.Subject)) || !contentaddr.Valid(string(r.Evidence)) || at.IsZero() {
			return r, domain.ErrAutomationDenied
		}
		r.At = at
		return r, nil
	}, `SELECT subject,evidence,revoked_at FROM automation_revocations ORDER BY rowid`)
}
