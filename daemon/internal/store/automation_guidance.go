package store

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
)

type guidanceState struct {
	vault       sg.Vault
	policy      sg.Policy
	control     domain.AutomationControl
	current     domain.AutomationSnapshot
	observation sg.Observation
	id          domain.Digest
	epoch       string
}

func (tx *ReadTx) guidanceVault(ctx context.Context) (sg.Vault, error) {
	var db string
	if err := tx.tx.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&db); err != nil {
		return "", err
	}
	if !filepath.IsAbs(db) {
		return "", domain.ErrAutomationDenied
	}
	return sg.Vault(filepath.Join(filepath.Dir(db), "automation-guidance")), nil
}

func (tx *ReadTx) guidanceAuthority(ctx context.Context, p domain.AutomationSnapshot) error {
	c, err := tx.LatestAutomationControl(ctx, p.Holder.Scope.RepositoryID, p.Holder.Scope.Role)
	if err != nil {
		return err
	}
	if c.Designation != p.Holder {
		return domain.ErrAutomationDenied
	}
	for _, id := range p.Grants {
		g, err := tx.AutomationGrant(ctx, id)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if !p.Includes(g) || now.Before(g.ValidFrom) || !now.Before(g.ValidUntil) {
			return domain.ErrAutomationDenied
		}
		if err := tx.checkAutomationRevocations(ctx, p, id); err != nil {
			return err
		}
	}
	return nil
}

func (tx *InternalTx) EnrollGuidance(ctx context.Context, p sg.Policy) error {
	source, err := p.Source()
	if err != nil {
		return err
	}
	c, err := tx.AutomationControl(ctx, p.Holder.Scope)
	if err != nil {
		return err
	}
	if c.Designation != p.Holder || c.Source != nil {
		return domain.ErrAutomationDenied
	}
	base, err := tx.LastAutomationSnapshot(ctx, p.Holder.Scope)
	if err != nil {
		return err
	}
	id, err := domain.AutomationDigest(base)
	if err != nil || id != p.Release || !base.Matches(c) {
		return domain.ErrAutomationDenied
	}
	if err := tx.guidanceAuthority(ctx, base); err != nil {
		return err
	}
	v, err := tx.guidanceVault(ctx)
	if err != nil {
		return err
	}
	if err := v.Enroll(p, id); err != nil {
		return err
	}
	c.Revision++
	c.Source = &source
	return tx.SetAutomationControl(ctx, c)
}

func (tx *ReadTx) guidanceState(ctx context.Context, s domain.AutomationScope) (guidanceState, error) {
	var g guidanceState
	c, err := tx.AutomationControl(ctx, s)
	if err != nil || c.Source == nil {
		return g, err
	}
	v, err := tx.guidanceVault(ctx)
	if err != nil {
		return g, err
	}
	policy, err := v.Policy(*c.Source)
	if err != nil || policy.Holder != c.Designation {
		return g, domain.ErrAutomationDenied
	}
	p, err := tx.LastAutomationSnapshot(ctx, s)
	if err != nil {
		return g, err
	}
	pin, err := domain.AutomationDigest(p)
	if err != nil {
		return g, err
	}
	if !p.Matches(c) && pin != policy.Release {
		return g, domain.ErrAutomationDenied
	}
	o, id, err := v.Read(c.Source.VersionPolicy, pin)
	if err != nil {
		return g, err
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return g, err
	}
	return guidanceState{vault: v, policy: policy, control: c, current: p, observation: o, id: id, epoch: state.SyncEpoch}, nil
}

func (tx *ReadTx) rolledBackGuidance(ctx context.Context, s domain.AutomationScope, text domain.Digest) (bool, error) {
	var replaced bool
	err := tx.tx.QueryRowContext(ctx, `WITH pins AS (
    SELECT json_extract(body,'$.holder.generation') AS generation, revision,
        json_extract(body,'$.guidance.commit') AS source, json_extract(body,'$.guidance.digest') AS text
    FROM automation_snapshots
    WHERE repository=? AND role=? AND json_extract(body,'$.guidance') IS NOT NULL),
selected AS (SELECT * FROM pins ORDER BY generation DESC, revision DESC LIMIT 1),
original AS (SELECT pins.* FROM pins JOIN selected ON pins.source=selected.source
    ORDER BY pins.generation, pins.revision LIMIT 1)
SELECT EXISTS(SELECT 1 FROM pins, selected, original
    WHERE pins.text=? AND pins.text<>selected.text
    AND (pins.generation, pins.revision) > (original.generation, original.revision))`,
		s.RepositoryID, s.Role, text).Scan(&replaced)
	return replaced, err
}

func (tx *ReadTx) checkGuidance(ctx context.Context, p domain.AutomationSnapshot) error {
	if p.Guidance == nil {
		return nil
	}
	g, err := tx.guidanceState(ctx, p.Holder.Scope)
	if err != nil || !p.Matches(g.control) || g.observation.Held || g.observation.RolledBack {
		return domain.ErrAutomationDenied
	}
	revoked, err := tx.AutomationRevoked(ctx, g.policy.Release)
	if err != nil {
		return err
	}
	if revoked {
		return domain.ErrAutomationDenied
	}
	now := time.Now().UTC()
	for _, snap := range []domain.AutomationSnapshot{g.current, p} {
		id, err := domain.AutomationDigest(snap)
		if err != nil {
			return err
		}
		o, _, err := g.vault.Read(g.observation.Policy, id)
		if err != nil || o.Held || o.RolledBack || o.Checking || o.Generation != g.observation.Generation {
			return domain.ErrAutomationDenied
		}
		r, err := g.vault.Receipt(o)
		if err != nil || !r.Fresh(g.epoch, now) || snap.Guidance == nil || r.History[0].Commit != snap.Guidance.Commit {
			return domain.ErrAutomationDenied
		}
		if err := tx.guidanceAuthority(ctx, snap); err != nil {
			return err
		}
		if g.current.Revision == p.Revision {
			break
		}
	}
	return nil
}

func (tx *ReadTx) PinnedGuidance(ctx context.Context, occurrence domain.Digest) (*domain.AutomationGuidance, error) {
	o, err := tx.AutomationOccurrence(ctx, occurrence)
	if err != nil {
		return nil, err
	}
	p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return nil, err
	}
	c, err := tx.AutomationControl(ctx, o.Event.Scope)
	if err != nil {
		return nil, err
	}
	if !c.Enabled || c.Paused || !p.Matches(c) {
		return nil, domain.ErrAutomationDenied
	}
	if err := tx.checkGuidance(ctx, p); err != nil {
		return nil, err
	}
	return p.Guidance, nil
}

type GuidanceStatus struct {
	Epoch                                    string
	Control, Snapshot, Observation           domain.Digest
	Commit                                   string
	Pending, Freshness, SourceHold, Rollback string
}

func (tx *ReadTx) GuidanceStatus(ctx context.Context, s domain.AutomationScope) (GuidanceStatus, error) {
	status := GuidanceStatus{Pending: "unavailable", Freshness: "unavailable", SourceHold: "unavailable", Rollback: "unavailable"}
	g, err := tx.guidanceState(ctx, s)
	if err != nil {
		if errors.Is(err, sg.ErrInvalid) || errors.Is(err, domain.ErrAutomationDenied) || errors.Is(err, ErrNotFound) {
			status.SourceHold = "held"
			return status, nil
		}
		return status, err
	}
	if g.control.Source == nil {
		return status, nil
	}
	status.Control, err = domain.AutomationDigest(g.control)
	status.Epoch = g.epoch
	if err != nil {
		return status, err
	}
	o := g.observation
	status.Snapshot, status.Observation = o.Snapshot, g.id
	status.SourceHold = "held"
	if o.Incompatible {
		status.Pending = "incompatible"
	} else if o.Offline || o.Checking || o.Admission == "" {
		status.Pending = "pending"
	}
	if o.RolledBack {
		status.Rollback = "rolled_back"
	}
	if g.current.Guidance != nil {
		status.Commit = g.current.Guidance.Commit
		status.Freshness = "stale"
		if r, err := g.vault.Receipt(o); err == nil && r.Fresh(g.epoch, time.Now().UTC()) {
			status.Freshness = "current"
		}
		if err := tx.checkGuidance(ctx, g.current); err == nil {
			status.SourceHold = "clear"
		} else if !errors.Is(err, domain.ErrAutomationDenied) {
			return status, err
		}
	}
	return status, nil
}

type GuidanceFetch func(context.Context, sg.Policy, string, string) (sg.Candidate, error)

func (g guidanceState) request(ctx context.Context, tx *ReadTx, a *sg.Authorization) (string, string, error) {
	o := g.observation
	if a == nil {
		if o.RolledBack {
			return "", "", domain.ErrAutomationDenied
		}
		if err := tx.guidanceAuthority(ctx, g.current); err != nil {
			return "", "", err
		}
		source, err := domain.AutomationDigest(g.control.Source)
		if err != nil {
			return "", "", err
		}
		for _, subject := range []domain.Digest{source, o.Policy, g.policy.Release} {
			revoked, err := tx.AutomationRevoked(ctx, subject)
			if err != nil {
				return "", "", err
			}
			if revoked {
				return "", "", domain.ErrAutomationDenied
			}
		}
		return o.Boundary, "", nil
	}
	control, err := domain.AutomationDigest(g.control)
	if err != nil {
		return "", "", err
	}
	if !g.control.Paused || !g.policy.Authorized(*a, g.epoch, control, g.id, o.Snapshot) {
		return "", "", domain.ErrAutomationDenied
	}
	target, err := tx.AutomationSnapshot(ctx, a.Decision.To)
	if err != nil {
		return "", "", err
	}
	if !target.Matches(g.control) || target.Guidance == nil {
		return "", "", domain.ErrAutomationDenied
	}
	if a.Decision.Action == "rollback" {
		if target.Revision >= g.current.Revision || target.Guidance.Commit == g.current.Guidance.Commit {
			return "", "", domain.ErrAutomationDenied
		}
	} else if !o.RolledBack || a.Decision.To != o.Snapshot {
		return "", "", domain.ErrAutomationDenied
	}
	if err := tx.guidanceAuthority(ctx, target); err != nil {
		return "", "", err
	}
	prior, _, err := g.vault.Read(o.Policy, a.Decision.To)
	if err != nil {
		return "", "", err
	}
	if _, err := g.vault.Receipt(prior); err != nil {
		return "", "", err
	}
	return target.Guidance.Commit, target.Guidance.Commit, nil
}

type GuidanceUpdate struct {
	Served     func() bool
	Decision   *sg.Authorization
	Revalidate domain.Digest
}

func (g guidanceState) historicalPin(ctx context.Context, tx *ReadTx, id domain.Digest) (guidanceState, error) {
	p, err := tx.AutomationSnapshot(ctx, id)
	if err != nil {
		return g, err
	}
	if p.Revision >= g.current.Revision || !p.Matches(g.control) {
		return g, domain.ErrAutomationDenied
	}
	if err := tx.guidanceAuthority(ctx, p); err != nil {
		return g, err
	}
	o, prior, err := g.vault.Read(g.observation.Policy, id)
	if err != nil {
		return g, err
	}
	o.Generation = g.observation.Generation
	g.current, g.observation, g.id = p, o, prior
	return g, nil
}

func (s *Store) RefreshGuidance(ctx context.Context, scope domain.AutomationScope, fetch GuidanceFetch, u GuidanceUpdate) error {
	var g, target guidanceState
	a := u.Decision
	automatic := u.Served != nil
	var boundary, exact string
	var reservation domain.Digest
	err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		var err error
		g, err = tx.guidanceState(ctx, scope)
		if err != nil || g.control.Source == nil {
			return err
		}
		if automatic && !u.Served() {
			return ErrStaleWrite
		}
		if automatic && (g.observation.RolledBack || time.Since(g.observation.Checked) < 5*time.Minute) {
			return nil
		}
		boundary, exact, err = g.request(ctx, &tx.ReadTx, a)
		if err != nil {
			return err
		}
		target = g
		if u.Revalidate != "" {
			if a != nil || automatic || g.current.Guidance == nil {
				return domain.ErrAutomationDenied
			}
			if err := tx.checkGuidance(ctx, g.current); err != nil {
				return err
			}
			target, err = g.historicalPin(ctx, &tx.ReadTx, u.Revalidate)
			if err != nil {
				return err
			}
			boundary = target.current.Guidance.Commit
			exact = boundary
		}
		pending := g.observation
		pending.Checking, pending.Checked, pending.Previous = true, time.Now().UTC(), g.id
		pending.Generation = g.id
		reservation, err = domain.AutomationDigest(pending)
		if err != nil {
			return err
		}
		return g.vault.Save(pending)
	})
	if err != nil {
		return err
	}
	if boundary == "" {
		if automatic {
			return nil
		}
		return domain.ErrAutomationDenied
	}
	candidate, fetchErr := fetch(ctx, g.policy, boundary, exact)
	recovery := g.observation.RecoveryBoundary
	if a == nil && exact == "" && recovery != "" && boundary == recovery && g.policy.Reviewed(candidate, boundary) && candidate.History[0].Commit == recovery {
		if !errors.Is(fetchErr, sg.ErrUnavailable) {
			if _, err := g.policy.Verify(candidate, boundary); fetchErr != nil || err != nil {
				g.observation.Generation = g.id
			}
		}
		exact = g.current.Guidance.Commit
		boundary = exact
		candidate, fetchErr = fetch(ctx, g.policy, boundary, exact)
	}
	var advice domain.AutomationGuidance
	if fetchErr == nil {
		advice, fetchErr = g.policy.Verify(candidate, boundary)
		if fetchErr == nil && exact != "" && a == nil && !reflect.DeepEqual(target.current.Guidance, &advice) {
			fetchErr = sg.ErrInvalid
		}
	}
	return s.WriteInternal(ctx, func(tx *InternalTx) error {
		current, err := tx.guidanceState(ctx, scope)
		if err != nil {
			return err
		}
		if reservation != current.id || g.control.Revision != current.control.Revision || g.epoch != current.epoch || !reflect.DeepEqual(g.policy, current.policy) || (automatic && !u.Served()) {
			return ErrStaleWrite
		}
		if _, _, err := g.request(ctx, &tx.ReadTx, a); err != nil {
			return err
		}
		if u.Revalidate != "" {
			if err := tx.guidanceAuthority(ctx, target.current); err != nil {
				return err
			}
			if fetchErr != nil {
				return g.publish(ctx, tx, sg.Candidate{}, advice, fetchErr, nil)
			}
			if err := target.publish(ctx, tx, candidate, advice, nil, nil); err != nil {
				return err
			}
			return g.vault.Save(g.observation)
		}
		if a != nil && fetchErr == nil {
			p, err := tx.AutomationSnapshot(ctx, a.Decision.To)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(p.Guidance, &advice) {
				fetchErr = sg.ErrInvalid
			}
		}
		return g.publish(ctx, tx, candidate, advice, fetchErr, a)
	})
}

func (g guidanceState) publish(ctx context.Context, tx *InternalTx, candidate sg.Candidate, advice domain.AutomationGuidance, problem error, a *sg.Authorization) error {
	now := time.Now().UTC()
	o := g.observation
	o.Checked, o.Previous, o.Decision = now, g.id, a
	refuse := func(cause error) error {
		o.Held = o.Held || o.Checking
		o.Checking = false
		o.Offline = errors.Is(cause, sg.ErrUnavailable)
		if !o.Offline {
			o.Generation = g.id
			o.Held, o.Incompatible = true, true
			if a == nil && g.policy.Reviewed(candidate, o.Boundary) {
				o.Boundary = candidate.History[0].Commit
			}
		}
		return errors.Join(cause, g.vault.Save(o))
	}
	if problem != nil {
		return refuse(problem)
	}
	if a == nil && g.current.Guidance != nil && g.current.Guidance.Commit != advice.Commit {
		var replay bool
		scope := g.policy.Holder.Scope
		err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_snapshots
WHERE project=? AND role=? AND repository=? AND revision<?
AND json_extract(body,'$.guidance.source.version_policy')=?
AND (json_extract(body,'$.guidance.commit')=? OR
     (json_extract(body,'$.guidance.digest')=? AND ?<>?)))`,
			scope.Project, scope.Role, scope.RepositoryID, g.current.Revision, o.Policy,
			advice.Commit, advice.Digest, advice.Digest, g.current.Guidance.Digest).Scan(&replay)
		if err != nil {
			return err
		}
		if replay {
			return refuse(sg.ErrInvalid)
		}
	}
	if g.current.Guidance == nil {
		replaced, err := tx.rolledBackGuidance(ctx, g.policy.Holder.Scope, advice.Digest)
		if err != nil {
			return err
		}
		if replaced {
			return refuse(sg.ErrInvalid)
		}
	}
	base, err := tx.AutomationSnapshot(ctx, g.policy.Release)
	if err != nil {
		return err
	}
	if err := tx.guidanceAuthority(ctx, base); err != nil {
		return refuse(err)
	}
	p := g.current
	change := !reflect.DeepEqual(p.Guidance, &advice)
	if change {
		if p.Guidance != nil && p.Guidance.Commit == advice.Commit {
			return refuse(sg.ErrInvalid)
		}
		p.Revision++
		p.Guidance = &advice
	}
	if err := tx.guidanceAuthority(ctx, p); err != nil {
		return refuse(err)
	}
	id, err := domain.AutomationDigest(p)
	if err != nil {
		return err
	}
	o.Snapshot, o.Held, o.Incompatible, o.Offline = id, false, false, false
	o.Checking = false
	o.RolledBack = a != nil && a.Decision.Action == "rollback"
	if o.RolledBack {
		o.RecoveryBoundary = o.Boundary
	}
	if a == nil && change {
		o.Boundary = advice.Commit
		o.RecoveryBoundary = ""
	}
	r := sg.Receipt{Snapshot: id, Manifest: domain.Digest(contentaddr.Sum(candidate.Files[sg.Manifest])), History: candidate.History, Verified: now, Expires: now.Add(time.Duration(g.policy.FreshSeconds) * time.Second), Epoch: g.epoch}
	if err := g.vault.Admit(o, r); err != nil {
		return err
	}
	if !change {
		return nil
	}
	if err := tx.acceptAutomationSnapshot(ctx, p); err != nil {
		return err
	}
	return g.vault.Save(g.observation)
}
