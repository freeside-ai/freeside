package daemoncompose

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type automationAuthorization struct {
	Payload    domain.Digest
	Grant      domain.AutomationGrantID
	Cost       int64
	Host       *domain.AutomationHost
	PR         int
	Head, Base string
	Changes    engine.AutomationChanges
}

type automationTransport interface {
	Supports(domain.AutomationAction) bool
	Check(context.Context, domain.AutomationOccurrence, domain.AutomationEffect) error
	Start(context.Context, domain.AutomationIntent, domain.AutomationOccurrence, domain.AutomationEffect, publish.InstallationToken) <-chan domain.AutomationReceipt
}

func transferEventID(event domain.AutomationEvent) (domain.Digest, error) {
	episode := event.ID
	if event.Merge != nil {
		episode = event.Merge.MergeCommitSHA
	}
	return engine.AutomationEpisode(event.Scope.RepositoryID, event.Scope.Role, event.PR, episode)
}

func transferEffectKey(event domain.AutomationEvent, effect domain.AutomationEffect) (domain.Digest, error) {
	id, err := transferEventID(event)
	if err != nil {
		return "", err
	}
	effect.Occurrence = id
	if effect.Host != nil {
		return domain.AutomationDigest(cleanupTarget(id, effect.Host, effect.Action))
	}
	return effect.Key()
}

func (live automationAdmission) coversEvent(event domain.AutomationEvent) bool {
	id, err := transferEventID(event)
	if err != nil || !live.admitsRestoration(event) || event.Position != event.At.Unix() || slices.Contains(live.handover.HandBacks, id) || slices.Contains(live.shared.HandBacks, id) {
		return false
	}
	for _, r := range live.RepairSlots {
		if r.Role == event.Scope.Role && r.PR == event.PR {
			return false
		}
	}
	if event.Merge != nil {
		match := func(r engine.AutomationRelease) bool {
			return r.Role == event.Scope.Role && r.PR == event.PR
		}
		i := slices.IndexFunc(live.shared.Releases, match)
		if i < 0 {
			if slices.ContainsFunc(live.handover.Releases, match) {
				return false
			}
		} else {
			r := live.shared.Releases[i]
			if r.Head != event.Merge.HeadSHA || r.MergeCommit != event.Merge.MergeCommitSHA {
				return false
			}
		}
	}
	if event.Position > live.handover.Cutoff.Unix() {
		return true
	}
	if event.Approval != nil {
		return slices.Contains(live.handover.PendingApprovals, id)
	}
	return slices.Contains(live.handover.UnfinishedCleanup, id)
}

func (a *AutomationController) Begin(ctx context.Context, o domain.AutomationOccurrence) (domain.Digest, error) {
	s := o.Event.Scope
	var c domain.AutomationControl
	var pin domain.AutomationSnapshot
	var report store.RepairSlot
	var confirmation domain.LandingConfirmation
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		c, err = tx.CurrentAutomationControl(ctx, s)
		if err != nil {
			return err
		}
		pin, err = tx.LastAutomationSnapshot(ctx, s)
		if err != nil || o.Landing == nil || o.Landing.Binding != nil {
			return err
		}
		slot, _, err := tx.RepairSlot(ctx, s.RepositoryID, o.Event.PR)
		if err == nil && slot.Confirmation != "" && !slot.Consumed && !slot.Parked {
			report = slot
			confirmation, err = tx.LandingConfirmation(ctx, slot.Confirmation)
		}
		return err
	})
	if err != nil {
		return "", err
	}
	o.Snapshot, err = domain.AutomationDigest(pin)
	if err != nil {
		return "", err
	}
	payload, err := domain.AutomationDigest(o)
	if err != nil {
		return "", err
	}
	if report.Occurrence != "" && report.Occurrence != payload {
		target, current, err := a.handBackTarget(ctx, report.Occurrence)
		if err != nil || current != report || target.Occurrence.Landing.Binding != nil || !a.supports(domain.ReportHandBack) || o.Landing.HeadRef != target.Occurrence.Landing.HeadRef || o.Landing.BaseRef != target.Occurrence.Landing.BaseRef {
			return "", domain.ErrAutomationDenied
		}
		if err := target.ConfirmRetirement(ctx, a.reader(), confirmation.Swap.Rework, o.Event); err != nil {
			return "", err
		}
	}
	live, err := a.admit(ctx, automationChallenge{Scope: s, Operation: "begin", Revision: c.Revision, Snapshot: o.Snapshot, Payload: payload})
	if err != nil {
		return "", err
	}
	var id domain.Digest
	err = a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		current, err := tx.CurrentAutomationControl(ctx, s)
		if err != nil {
			return err
		}
		if !live.coversEvent(o.Event) || current.Revision != c.Revision || current.Transfer == nil || current.Transfer.Exclusion != live.Transfer {
			return store.ErrStaleWrite
		}
		if _, _, err = a.verify(ctx, &tx.ReadTx, live); err != nil {
			return err
		}
		if err = a.checkPin(ctx, &tx.ReadTx, live, pin); err != nil {
			return err
		}
		local := o.Cleanup != nil && o.Cleanup.HeadRepositoryID == s.RepositoryID
		if local {
			prior, readErr := tx.AutomationOccurrences(ctx, s)
			if readErr != nil {
				return readErr
			}
			local = !slices.ContainsFunc(prior, func(p domain.AutomationOccurrence) bool { return p.Event.ID == o.Event.ID })
		}
		if r := live.Restoration; r != nil && o.Event.Approval != nil {
			if err := tx.CheckRepairReturn(ctx, o.Event, r.Decision, r.Generation, r.VerifiedAt); err != nil {
				return err
			}
		}
		if report.Occurrence != "" && report.Occurrence != payload {
			if err := tx.RetireExternalReport(ctx, report, o.Event); err != nil {
				return err
			}
		}
		id, err = tx.BeginAutomation(ctx, o)
		if err == nil && local {
			return a.pinHostBindings(ctx, &tx.ReadTx, id, pin, live.consent.Administrator)
		}
		return err
	})
	return id, err
}

func (a *AutomationController) proof(ctx context.Context, tx *store.ReadTx, live automationAdmission, o domain.AutomationOccurrence, e domain.AutomationEffect) (domain.AutomationProof, string, error) {
	var zero domain.AutomationProof
	project, protected, err := a.verify(ctx, tx, live)
	if err != nil {
		return zero, "", err
	}
	s := o.Event.Scope
	c, err := tx.CurrentAutomationControl(ctx, s)
	if err != nil {
		return zero, "", err
	}
	p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return zero, "", err
	}
	if err = a.checkPin(ctx, tx, live, p); err != nil {
		return zero, "", err
	}
	key, err := transferEffectKey(o.Event, e)
	if err != nil || slices.Contains(live.handover.Confirmed, key) || slices.Contains(live.shared.Confirmed, key) {
		return zero, "", domain.ErrAutomationDenied
	}
	_, confirmed, err := automationHistory(ctx, tx, s)
	if err != nil {
		return zero, "", err
	}
	if confirmed[key] {
		return zero, "", domain.ErrAutomationDenied
	}
	x := live.Effect
	id, err := domain.AutomationDigest(e)
	if err != nil || !live.coversEvent(o.Event) || x == nil || x.Payload != id || live.Challenge.Payload != id || x.Head != e.Head || x.PR != o.Event.PR ||
		x.Base != "refs/heads/"+strings.TrimPrefix(project.BaseRef, "refs/heads/") || !reflect.DeepEqual(x.Host, e.Host) ||
		!p.Matches(c) || c.Revision != live.Challenge.Revision || c.Transfer == nil || c.Transfer.Exclusion != live.Transfer {
		return zero, "", domain.ErrAutomationDenied
	}
	if (e.Host != nil && e.Maintenance == nil) || !a.supports(e.Action) {
		return zero, "", domain.ErrAutomationUnsupported
	}
	for _, subject := range []domain.Digest{e.Occurrence, id} {
		revoked, err := tx.AutomationRevoked(ctx, subject)
		if err != nil {
			return zero, "", err
		}
		if revoked {
			return zero, "", domain.ErrAutomationDenied
		}
	}
	if o.Landing != nil {
		if r := live.Restoration; r != nil {
			if err := tx.CheckRepairReturn(ctx, o.Event, r.Decision, r.Generation, r.VerifiedAt); err != nil {
				return zero, "", err
			}
		}
		if o.Landing.BaseRef != x.Base || o.Event.Approval.ActorID == p.Holder.BotID ||
			!x.Changes.Permitted(protected, o.Landing.DeclaredScope) || !x.Changes.Permitted(protected, project.AllowedPaths) {
			return zero, "", domain.ErrAutomationDenied
		}
		if b := o.Landing.Binding; b != nil {
			unit, err := tx.GetWorkUnitDeclaration(ctx, b.UnitID)
			if err != nil {
				return zero, "", err
			}
			policy, err := tx.GetResolvedPolicy(ctx, unit.RunID)
			if err != nil {
				return zero, "", err
			}
			if unit.ProjectID != s.Project || policy.Digest != live.consent.Enrollment.Bounds.Policy {
				return zero, "", domain.ErrAutomationDenied
			}
		}
	} else if o.Event.Merge.BaseRef != x.Base || o.Event.Merge.Repo != project.Repo {
		return zero, "", domain.ErrAutomationDenied
	}
	if cleanupAction(e.Action) {
		policy, err := a.cleanupPolicy(live.consent.Enrollment.Bounds.Policy)
		if err != nil {
			return zero, "", err
		}
		if !policy.Permits(e) {
			return zero, "", domain.ErrAutomationDenied
		}
	}
	checks := operations.AutomationPreflight(live.Designation, project.BaseRef, live.Probe)
	if !slices.ContainsFunc(checks, func(c operations.AutomationCheck) bool {
		return c.Operation == string(e.Action) && len(c.Denied) == 0 && (e.Host != nil || live.Probe.Permissions != nil)
	}) {
		return zero, "", domain.ErrAutomationDenied
	}
	return domain.AutomationProof{
		ControlRevision: c.Revision, Designation: live.Designation, Consent: live.consent.Enrollment.Holder, Machine: live.Designation,
		Bounds: live.consent.Enrollment.Bounds, AdmittedSnapshot: o.Snapshot, InstalledBuild: live.Challenge.Build, AuthorizedEffect: x.Payload, Grant: x.Grant,
		Host: x.Host, Now: a.now().UTC(), Epoch: live.Epoch, Fence: live.Fence, Supported: true,
	}, project.Repo, nil
}

func (a *AutomationController) Dispatch(ctx context.Context, key domain.Digest) error {
	return a.dispatch(ctx, key, nil)
}

func (a *AutomationController) dispatch(ctx context.Context, key domain.Digest, local *preparedMaintenance) error {
	var e domain.AutomationEffect
	var o domain.AutomationOccurrence
	var q automationChallenge
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		e, err = tx.AutomationEffect(ctx, key)
		if err != nil {
			return err
		}
		o, err = tx.AutomationOccurrence(ctx, e.Occurrence)
		if err != nil {
			return err
		}
		c, err := tx.CurrentAutomationControl(ctx, o.Event.Scope)
		if err != nil {
			return err
		}
		q = automationChallenge{Scope: o.Event.Scope, Revision: c.Revision, Operation: "dispatch", Snapshot: o.Snapshot}
		q.Payload, err = domain.AutomationDigest(e)
		return err
	})
	if err != nil {
		return err
	}
	if handBackAction(e.Action) || e.Action == domain.UpdatePRRef || e.Action == domain.MergePR {
		return domain.ErrAutomationDenied
	}
	if !a.supports(e.Action) || (e.Host == nil) != (local == nil) || (e.Host == nil && a.mint == nil) ||
		(local != nil && (q.Payload != local.payload || !local.matches(o, e))) {
		return domain.ErrAutomationUnsupported
	}
	live, err := a.admit(ctx, q)
	if err != nil {
		return err
	}
	if _, busy := a.active.LoadOrStore(key, true); busy {
		return domain.ErrAutomationDenied
	}
	defer a.active.Delete(key)
	var intent domain.AutomationIntent
	var repo string
	err = a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		proof, r, err := a.proof(ctx, &tx.ReadTx, live, o, e)
		if err != nil {
			return err
		}
		repo = r
		if local != nil && proof.Grant != local.binding.Grant {
			return domain.ErrAutomationDenied
		}
		intent, err = tx.StartAutomationAttempt(ctx, key, live.Effect.Cost, proof)
		return err
	})
	if err != nil {
		return err
	}
	var result <-chan domain.AutomationReceipt
	if local != nil {
		var sent bool
		sent, err = a.sendMaintenance(ctx, q, o, e, intent, local)
		if sent || err == nil {
			return err
		}
	} else {
		result, err = a.send(ctx, q, o, e, intent, repo, live.Designation)
	}
	if err != nil {
		receipt, digestErr := notSent(intent, a.now())
		if digestErr != nil {
			return digestErr
		}
		if saveErr := a.settle(context.WithoutCancel(ctx), intent, e, receipt); saveErr != nil {
			return saveErr
		}
		return err
	}
	select {
	case receipt, ok := <-result:
		if !ok {
			return domain.ErrAutomationDenied
		}
		return a.settle(ctx, intent, e, receipt)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func notSent(i domain.AutomationIntent, now time.Time) (domain.AutomationReceipt, error) {
	r := domain.AutomationReceipt{Payload: i.Payload, Observed: now.UTC()}
	evidence, err := domain.AutomationDigest(struct {
		Intent  domain.AutomationIntent
		NotSent bool
	}{i, true})
	if err != nil {
		return r, err
	}
	r.Absence = &evidence
	r.Attempt, err = domain.AutomationDigest(i)
	return r, err
}

func (a *AutomationController) send(ctx context.Context, q automationChallenge, o domain.AutomationOccurrence, e domain.AutomationEffect, i domain.AutomationIntent, repo string, h domain.AutomationHolder) (<-chan domain.AutomationReceipt, error) {
	var token publish.InstallationToken
	var transport automationTransport
	if e.Host == nil {
		transport = a.transportFor(e.Action)
		if transport == nil {
			return nil, domain.ErrAutomationUnsupported
		}
		var err error
		token, err = a.mint(ctx, repo, h, e.Action)
		if err != nil {
			return nil, domain.ErrAutomationDenied
		}
		if err := transport.Check(ctx, o, e); err != nil {
			return nil, err
		}
	}
	live, err := a.admit(ctx, q)
	if err != nil {
		return nil, err
	}
	if e.Host == nil {
		rights, err := publish.AutomationPermissions(e.Action)
		if err != nil || rights != token.Permissions || token.Repo != repo || token.RepositoryID != h.Scope.RepositoryID ||
			token.InstallationID != h.AppInstallationID || token.RegistrationID != h.AppID || token.Token.Reveal() == "" {
			return nil, domain.ErrAutomationDenied
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var validUntil time.Time
	var result <-chan domain.AutomationReceipt
	err = a.st.WithAutomationDispatch(ctx, func(tx *store.ReadTx) error {
		proof, r, err := a.proof(ctx, tx, live, o, e)
		if err != nil {
			return err
		}
		if r != repo || live.Effect.Cost != i.Cost || live.Designation != h {
			return domain.ErrAutomationDenied
		}
		validUntil, err = tx.CheckReservedAutomation(ctx, i, proof)
		return err
	}, func() error {
		now := a.now()
		if now.Before(i.Started) || !now.Before(validUntil) || !now.Before(live.Expires) || (e.Host == nil && !now.Before(token.ExpiresAt)) {
			return domain.ErrAutomationDenied
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		result = transport.Start(ctx, i, o, e, token)
		return nil
	})
	return result, err
}

func (a *AutomationController) settle(ctx context.Context, i domain.AutomationIntent, e domain.AutomationEffect, r domain.AutomationReceipt) error {
	if !r.Matches(i, e) || r.Observed.After(a.now()) {
		return domain.ErrAutomationDenied
	}
	return a.st.WriteInternal(ctx, func(tx *store.InternalTx) error { _, err := tx.ReconcileAutomation(ctx, r); return err })
}

type automationWork struct {
	hosts               []hostTask
	repository          []repositoryCleanupStatus
	dropped             map[domain.Digest]bool
	disposed            map[hostTarget]bool
	unknown             map[domain.Digest]store.AutomationWork
	started, unfinished []domain.Digest
}

func (a *AutomationController) unknownAutomation(ctx context.Context, tx *store.ReadTx, s domain.AutomationScope) (map[domain.Digest]store.AutomationWork, error) {
	backlog, err := a.automationBacklog(ctx, tx, s)
	return backlog.unknown, err
}

func automationHistory(ctx context.Context, tx *store.ReadTx, s domain.AutomationScope) ([]domain.AutomationScope, map[domain.Digest]bool, error) {
	scopes, err := tx.AutomationScopes(ctx)
	if err != nil {
		return nil, nil, err
	}
	var aliases []domain.AutomationScope
	confirmed := map[domain.Digest]bool{}
	for _, scope := range scopes {
		if scope.RepositoryID != s.RepositoryID || scope.Role != s.Role {
			continue
		}
		aliases = append(aliases, scope)
		history, err := tx.AutomationControlHistory(ctx, scope)
		if err != nil {
			return nil, nil, err
		}
		for _, c := range history {
			if c.Transfer != nil {
				for _, key := range c.Transfer.Confirmed {
					confirmed[key] = true
				}
			}
		}
	}
	return aliases, confirmed, nil
}

func (a *AutomationController) automationBacklog(ctx context.Context, tx *store.ReadTx, s domain.AutomationScope) (automationWork, error) {
	backlog := automationWork{unknown: map[domain.Digest]store.AutomationWork{}}
	aliases, confirmed, err := automationHistory(ctx, tx, s)
	if err != nil {
		return backlog, err
	}
	for _, scope := range aliases {
		occurrences, err := tx.AutomationOccurrences(ctx, scope)
		if err != nil {
			return backlog, err
		}
		for _, o := range occurrences {
			id, err := domain.AutomationDigest(o)
			if err != nil {
				return backlog, err
			}
			work, err := tx.UnfinishedAutomation(ctx, id)
			if err != nil {
				return backlog, err
			}
			episode, err := transferEventID(o.Event)
			if err != nil {
				return backlog, err
			}
			backlog.started = append(backlog.started, episode)
			if o.Cleanup != nil && o.Cleanup.HeadRepositoryID == scope.RepositoryID {
				if err := a.hostBacklog(ctx, tx, &backlog, o, id, work, confirmed); err != nil {
					return backlog, err
				}
			}
			if o.Cleanup != nil {
				if err := a.repositoryBacklog(ctx, tx, &backlog, o, id, work, confirmed); err != nil {
					return backlog, err
				}
			}
			for _, w := range work {
				if obligation, err := w.Effect.Key(); err != nil {
					return backlog, err
				} else if backlog.dropped[obligation] {
					continue
				}
				if e := w.Effect; e.Host != nil && w.Uncertain == nil && backlog.disposed[cleanupTarget(id, e.Host, e.Action)] {
					continue
				}
				key, err := transferEffectKey(o.Event, w.Effect)
				if err != nil {
					return backlog, err
				}
				if !confirmed[key] || w.Uncertain != nil {
					backlog.unfinished = append(backlog.unfinished, key)
				}
				if w.Uncertain == nil {
					continue
				}
				attempt, err := domain.AutomationDigest(w.Uncertain)
				if err != nil {
					return backlog, err
				}
				backlog.unknown[attempt] = w
			}
		}
	}
	return backlog, nil
}

type observedAutomation struct {
	Receipt   domain.AutomationReceipt
	Signature []byte
}

func (a *AutomationController) reconcile(ctx context.Context, tx *store.InternalTx, s domain.AutomationScope, targets []domain.Digest, invalid *bool) error {
	pending, err := a.unknownAutomation(ctx, &tx.ReadTx, s)
	if err != nil || len(pending) == 0 {
		return err
	}
	c, err := a.consent(s)
	if err != nil {
		return domain.ErrAutomationUnsupported
	}
	for id, w := range pending {
		if targets != nil && !slices.Contains(targets, id) {
			continue
		}
		if _, busy := a.active.Load(w.Effect.Occurrence); busy {
			continue
		}
		if _, busy := a.active.Load(w.Uncertain.Obligation); busy {
			continue
		}
		var observation observedAutomation
		if err := a.readFile(filepath.Join("receipts", contentaddr.Hex(string(id))), &observation); err != nil {
			continue
		}
		r := observation.Receipt
		b, err := json.Marshal(r)
		if err != nil || !ed25519.Verify(c.Administrator, b, observation.Signature) || !r.Matches(*w.Uncertain, w.Effect) || r.Observed.After(a.now()) {
			if invalid != nil {
				*invalid = true
				continue
			}
			return domain.ErrAutomationDenied
		}
		if _, err = tx.ReconcileAutomation(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func (a *AutomationController) Recover(ctx context.Context, s domain.AutomationScope) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	var invalid bool
	err := a.st.WriteInternal(ctx, func(tx *store.InternalTx) error { return a.reconcile(ctx, tx, s, nil, &invalid) })
	if err == nil && invalid {
		return domain.ErrAutomationDenied
	}
	return err
}

func (a *AutomationController) recoverAtStart(ctx context.Context) error {
	var scopes []domain.AutomationScope
	if err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		scopes, err = tx.AutomationScopes(ctx)
		return err
	}); err != nil {
		return err
	}
	for _, s := range scopes {
		if err := a.Recover(ctx, s); err != nil && !errors.Is(err, domain.ErrAutomationUnsupported) && !errors.Is(err, domain.ErrAutomationDenied) {
			return err
		}
	}
	return nil
}
