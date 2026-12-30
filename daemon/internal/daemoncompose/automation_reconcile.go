package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type automationCandidate struct {
	Grant         domain.AutomationEvent
	Pull          publish.AutomationPull
	NeedsAdoption bool
}

type automationSnapshot struct {
	control   domain.AutomationControl
	progress  domain.AutomationProgress
	events    []domain.AutomationEvent
	adoption  int64
	selection store.LandingSelection
}

func (s automationSnapshot) active() bool { return s.control.Enabled && !s.control.Paused }

func (r *ActiveResourceReconciler) readAutomation(ctx context.Context, tx *store.ReadTx, project ServedProject, scope domain.AutomationScope) (automationSnapshot, error) {
	var snap automationSnapshot
	control, err := tx.AutomationControl(ctx, scope)
	if err != nil || control.Revision == 0 {
		return snap, err
	}
	if !control.Enabled || control.Paused {
		if r.automation == nil || scope.Role != domain.LandApprovedPRs {
			return snap, nil
		}
		pending, err := r.automation.scopeMerges(ctx, tx, scope)
		if err != nil || len(pending) == 0 {
			return snap, err
		}
	}
	registered, err := tx.GetProject(ctx, scope.Project)
	if err != nil {
		return snap, err
	}
	if registered.Repo != project.Repo || control.Designation.Scope != scope {
		return snap, domain.ErrAutomationDenied
	}
	progress, err := tx.AutomationProgress(ctx, scope)
	if err != nil {
		return snap, err
	}
	history, err := tx.AutomationControlHistory(ctx, scope)
	if err != nil {
		return snap, err
	}
	for _, revision := range history {
		if revision.Transfer == nil {
			continue
		}
		if progress.Revision == 0 && progress.Cutoff == 0 {
			progress.Cutoff = revision.Transfer.Cutoff.Unix()
			progress.Through = progress.Cutoff
		}
		if revision.Designation == control.Designation {
			snap.adoption = max(snap.adoption, revision.Transfer.Cutoff.Unix())
		}
	}
	if progress.Cutoff <= 0 {
		return snap, errors.New("missing automation adoption cutoff")
	}
	snap.control, snap.progress = control, progress
	snap.adoption = max(snap.adoption, progress.Cutoff)
	return snap, nil
}

func (r *ActiveResourceReconciler) reconcileAutomation(ctx context.Context, project ServedProject, scope domain.AutomationScope) ([]automationCandidate, error) {
	var snap automationSnapshot
	err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		snap, err = r.readAutomation(ctx, tx, project, scope)
		if err != nil || snap.control.Revision == 0 {
			return err
		}
		if scope.Role == domain.LandApprovedPRs && r.automation != nil && snap.active() {
			if _, err = tx.CurrentAutomationControl(ctx, scope); err != nil {
				return err
			}
			snap.selection, err = tx.LandingSelection(ctx, scope.RepositoryID)
			if err != nil {
				return err
			}
		}
		snap.events, err = tx.AutomationEvents(ctx, scope)
		return err
	})
	if err != nil || snap.control.Revision == 0 {
		if err == nil && scope.Role == domain.MergeCleanup && r.automation != nil {
			err = r.automation.settleObserved(ctx, scope)
		}
		return nil, err
	}
	watch := publish.AutomationWatch{Repo: project.Repo, Scope: scope, OwnerID: snap.control.Designation.OwnerID, Cutoff: snap.progress.Cutoff, Known: map[int]bool{}}
	for _, e := range snap.events {
		watch.Known[e.PR] = true
	}
	through := r.Now().Unix() - 1
	pulls, scanErr := r.discoverAutomation(ctx, watch)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	observedAt := r.Now().UTC()
	events, candidates, evidenceErr := automationEvidence(watch, pulls, snap, observedAt)
	gap := errors.Join(scanErr, evidenceErr)
	err = r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if !slices.ContainsFunc(r.automationProjects(), func(p ServedProject) bool { return p.ProjectID == project.ProjectID && samePlace(p, project) }) {
			return store.ErrStaleWrite
		}
		current, err := r.readAutomation(ctx, &tx.ReadTx, project, scope)
		if err != nil {
			return err
		}
		if current.control.Revision != snap.control.Revision || current.progress.Revision != snap.progress.Revision {
			return store.ErrStaleWrite
		}
		next := snap.progress
		next.Revision++
		next.Through = max(next.Through, through)
		next.Gaps = nil
		for _, event := range events {
			if err := tx.ObserveAutomation(ctx, event, nil); err != nil {
				return err
			}
		}
		if gap != nil {
			next.Through = max(next.Through, next.Cutoff+1)
			next.Gaps = []domain.AutomationGap{{First: next.Cutoff + 1, Last: next.Through}}
		} else if next.Through > max(through, next.Cutoff) {
			next.Gaps = []domain.AutomationGap{{First: max(through, next.Cutoff) + 1, Last: next.Through}}
		}
		if err := tx.AdvanceAutomationProgress(ctx, next); err != nil {
			return err
		}
		snap.progress = next
		return nil
	})
	if err != nil || gap != nil {
		return nil, errors.Join(err, gap)
	}
	if scope.Role == domain.LandApprovedPRs && r.automation != nil {
		if len(snap.progress.Gaps) > 0 {
			return nil, store.ErrStaleWrite
		}
		hold, err := r.confirmMerges(ctx, watch, snap, pulls)
		if !snap.active() {
			return nil, err
		}
		if err != nil || hold != "" {
			return candidates, errors.Join(err, r.mergeHold(ctx, scope, snap.selection, hold))
		}
		if r.landing != nil && snap.selection.Occurrence != "" {
			if err := r.recoverLanding(ctx, watch, snap, pulls); err != nil {
				return candidates, errors.Join(err, r.landingHold(ctx, scope, snap.selection, "Reconcile the pending update or hand-back with independent evidence"))
			}
		}
		denied, err := r.closeLanding(ctx, watch, snap, pulls)
		if err != nil {
			return candidates, errors.Join(err, r.mergeHold(ctx, scope, snap.selection, "Read on GitHub how this closed pull request ended. The next scan tries again"))
		}
		return candidates, errors.Join(denied, r.selectLanding(ctx, watch, snap, pulls, candidates))
	}
	if scope.Role == domain.MergeCleanup && r.automation != nil {
		if len(snap.progress.Gaps) > 0 {
			return nil, store.ErrStaleWrite
		}
		return candidates, r.automation.cleanRepository(ctx, project, snap.control, r.judgeCleanup)
	}
	return candidates, nil
}

func automationEvidence(w publish.AutomationWatch, pulls []publish.AutomationPull, snap automationSnapshot, now time.Time) ([]domain.AutomationEvent, []automationCandidate, error) {
	known := map[string]domain.AutomationEvent{}
	merges := map[int]string{}
	for _, e := range snap.events {
		known[e.ID] = e
		if e.Merge != nil {
			merges[e.PR] = e.ID
		}
	}
	seen := map[string]domain.AutomationEvent{}
	var events []domain.AutomationEvent
	var candidates []automationCandidate
	var failures []error
	closed := map[int]bool{}
	for _, p := range pulls {
		if w.Scope.Role == domain.LandApprovedPRs && !p.Open {
			closed[p.Number] = true
			continue
		}
		changes := pullEvents(w, p, now)
		var latest domain.AutomationEvent
		tied := false
		for _, e := range changes {
			if err := e.Validate(); err != nil {
				return nil, nil, err
			}
			if e.Merge != nil {
				if id := merges[e.PR]; id != "" && id != e.ID {
					return nil, nil, store.ErrImmutableConflict
				}
				merges[e.PR] = e.ID
			}
			if old, ok := seen[e.ID]; ok {
				if !reflect.DeepEqual(e, old) {
					return nil, nil, store.ErrImmutableConflict
				}
				continue
			}
			seen[e.ID] = e
			if old, ok := known[e.ID]; ok {
				if old.Merge != nil && e.Merge != nil && !e.Merge.MaterialChangeFrom(*old.Merge) {
					e.Merge = old.Merge
				}
				if !reflect.DeepEqual(e, old) {
					return nil, nil, store.ErrImmutableConflict
				}
				delete(known, e.ID)
			} else {
				events = append(events, e)
			}
			if e.Kind == domain.ApprovalObserved || e.Kind == domain.WithdrawalObserved {
				if e.Position > latest.Position {
					latest = e
					tied = false
				} else if e.Position == latest.Position {
					tied = true
				}
			}
		}
		if w.Scope.Role == domain.LandApprovedPRs && p.Open {
			if tied || p.Approved != (latest.Kind == domain.ApprovalObserved) {
				failures = append(failures, fmt.Errorf("PR %d has ambiguous approval history", p.Number))
			} else if p.Approved {
				candidates = append(candidates, automationCandidate{Grant: latest, Pull: p, NeedsAdoption: latest.Position <= snap.adoption})
			}
		}
	}
	for _, e := range known {
		if !closed[e.PR] {
			failures = append(failures, errors.New("previously observed automation history missing"))
			break
		}
	}
	return events, candidates, errors.Join(failures...)
}

func pullEvents(w publish.AutomationWatch, p publish.AutomationPull, now time.Time) []domain.AutomationEvent {
	if w.Scope.Role == domain.MergeCleanup {
		if p.MergedAt == nil || p.Open || p.MergedAt.Unix() < w.Cutoff {
			return nil
		}
		fact := domain.PullMergeFact{
			Repo: w.Repo, RepositoryID: w.Scope.RepositoryID, PRNumber: p.Number, State: domain.PullRequestClosed,
			Merged: true, MergeCommitSHA: p.MergeCommit, BaseRef: p.BaseRef, HeadSHA: p.HeadSHA, ObservedAt: now,
		}
		return []domain.AutomationEvent{{
			Scope: w.Scope, PR: p.Number, ID: fmt.Sprintf("merge/%d/%s", p.Number, p.MergeCommit),
			Position: p.MergedAt.Unix(), At: p.MergedAt.UTC(), Kind: domain.MergeObserved, Merge: &fact,
		}}
	}
	var events []domain.AutomationEvent
	for _, v := range p.History {
		e := domain.AutomationEvent{Scope: w.Scope, PR: p.Number, ID: v.ID, Position: v.At.Unix(), At: v.At.UTC(), Kind: v.Kind}
		switch v.Kind {
		case domain.ApprovalObserved:
			e.Approval = &domain.AutomationLabelEvent{ActorID: v.ActorID}
		case domain.WithdrawalObserved:
			e.Withdrawal = &domain.AutomationLabelEvent{ActorID: v.ActorID}
		case domain.HeadChangeObserved:
			e.Push = &domain.AutomationPush{ActorID: v.ActorID, Before: v.Before, After: v.After}
		case domain.MergeObserved:
		}
		events = append(events, e)
	}
	return events
}
