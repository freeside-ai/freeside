package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
)

type LandingSelection struct {
	Serial                            int64
	CoverageRevision                  int64
	Generation, ControlRevision       int64
	Occurrence, GrantEvidence, Advice domain.Digest
	PR                                int
	Event, ApprovedHead, Head, Tip    string
	OwnerOrder                        []int
	Holds                             []string
	OmittedHolds                      int
}

type landingProgress struct {
	domain.AutomationProgress
	Selection *LandingSelection `json:"selection,omitempty"`
}

func (tx *ReadTx) LandingSelection(ctx context.Context, repo int64) (LandingSelection, error) {
	row, err := scanAutomation[landingProgress](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM automation_progress
 WHERE repository=? AND role=? AND json_extract(body,'$.selection.Serial') IS NOT NULL
 ORDER BY json_extract(body,'$.selection.Serial') DESC LIMIT 1`, repo, domain.LandApprovedPRs))
	if errors.Is(err, ErrNotFound) {
		return LandingSelection{}, nil
	}
	if err != nil {
		return LandingSelection{}, err
	}
	return *row.Selection, nil
}

func (tx *InternalTx) SaveLandingSelection(ctx context.Context, progress domain.AutomationProgress, next LandingSelection) error {
	control, err := tx.CurrentAutomationControl(ctx, progress.Scope)
	if err != nil {
		return err
	}
	if !control.Enabled || control.Paused {
		return domain.ErrAutomationDenied
	}
	current, err := tx.LandingSelection(ctx, progress.Scope.RepositoryID)
	if err != nil {
		return err
	}
	if next.Serial != current.Serial || progress.Scope.Role != domain.LandApprovedPRs {
		return ErrStaleWrite
	}
	if current.Occurrence != "" && current.Occurrence != next.Occurrence {
		work, err := tx.UnfinishedAutomation(ctx, current.Occurrence)
		if err != nil {
			return err
		}
		if len(work) > 0 {
			return ErrStaleWrite
		}
	}
	progress.Revision++
	if err = tx.checkAutomationProgress(ctx, progress); err != nil {
		return err
	}
	next.Serial++
	next.CoverageRevision = progress.Revision
	next.Generation, next.ControlRevision = control.Designation.Generation, control.Revision
	return tx.writeProgress(ctx, landingProgress{progress, &next})
}

type LandingProof struct {
	Bounds             domain.AutomationBounds
	Protected, Allowed []string
	Occurrence         domain.AutomationOccurrence
	GrantEvidence      domain.Digest
	Proposed           []domain.LandingTreeChange
	Pushes             []domain.AutomationEvent
	Request            ReadinessRequest
	Advice             domain.Digest
}

func (tx *ReadTx) LandingDeclaration(ctx context.Context, repository int64, pr int) (*domain.WorkUnitDeclaration, error) {
	units, err := queryAll(ctx, tx.tx, func(row scanner) (domain.WorkUnitID, error) {
		var id domain.WorkUnitID
		err := row.Scan(&id)
		return id, err
	}, `SELECT unit_id FROM work_unit_pr_bindings WHERE repository_id=? AND pr_number=?`, repository, pr)
	if err != nil || len(units) == 0 {
		return nil, err
	}
	if len(units) != 1 {
		return nil, domain.ErrAutomationDenied
	}
	d, err := tx.GetWorkUnitDeclaration(ctx, units[0])
	return &d, err
}

func (tx *ReadTx) bindLanding(ctx context.Context, o *domain.AutomationOccurrence, p LandingProof, head string, since time.Time) error {
	e := o.Event
	d, err := tx.LandingDeclaration(ctx, e.Scope.RepositoryID, e.PR)
	if err != nil {
		return err
	}
	if d == nil {
		return tx.checkAutomationBinding(ctx, *o, head)
	}
	pending, err := tx.UnmergedPrerequisites(ctx, e.Scope.RepositoryID, d.DependsOnIssues, since)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		return &domain.PrerequisitesUnmergedError{Hold: domain.PrerequisiteHold{Issues: pending}}
	}
	if d.ProjectID != e.Scope.Project || !slices.Equal(d.DeclaredPaths, o.Landing.DeclaredScope) {
		return domain.ErrAutomationDenied
	}
	policy, err := tx.GetResolvedPolicy(ctx, d.RunID)
	if err != nil {
		return err
	}
	if policy.Digest != p.Bounds.Policy {
		return domain.ErrAutomationDenied
	}
	b, err := tx.EffectiveWorkUnitPRBinding(ctx, d.ID)
	if err != nil {
		return err
	}
	item, err := tx.PublishedProductionReadyItemID(ctx, d.RunID)
	if err != nil {
		return err
	}
	ready, err := tx.GetReadyItemPRBinding(ctx, item)
	if err != nil {
		return err
	}
	entry, err := tx.GetInbox(ctx, publicationrecord.OutcomeKey(ready.PublicationIdentity))
	if err != nil {
		return err
	}
	outcome, err := decodeReadyPublicationOutcome(entry.Payload)
	if err != nil {
		return err
	}
	covers, err := tx.WorkUnitBindingCovers(ctx, b, ready.HeadSHA)
	if err != nil {
		return err
	}
	if !covers || "refs/heads/"+outcome.Branch != o.Landing.HeadRef || ready.RunID != d.RunID || ready.Repo != b.Repo || ready.RepositoryID != b.RepositoryID || ready.PRNumber != b.PRNumber || ready.BaseRef != b.BaseRef || e.At.Before(ready.RecordedAt) {
		return domain.ErrAutomationDenied
	}
	if o.Landing.Binding == nil {
		if b.HeadSHA != e.Approval.Head || b.RecordedAt.After(e.At) {
			return domain.ErrAutomationDenied
		}
		o.Landing.Binding = &b
	}
	if err = tx.checkAutomationBinding(ctx, *o, head); err != nil {
		return err
	}
	o.Landing.Proof, err = domain.LandingApprovalDigest(e, ready, *o.Landing, p.Proposed)
	return err
}

func (tx *InternalTx) ConfirmLanding(ctx context.Context, p LandingProof, since time.Time) (domain.Digest, error) {
	o, r := p.Occurrence, p.Request
	if o.Landing == nil || o.Event.Approval == nil || r.PR != o.Event.PR || r.Scope != o.Event.Scope || r.Admission.Snapshot != o.Snapshot || !contentaddr.Valid(string(p.GrantEvidence)) {
		return "", domain.ErrAutomationDenied
	}
	if err := tx.bindLanding(ctx, &o, p, r.Facts.Head, since); err != nil {
		return "", err
	}
	if err := o.Validate(); err != nil {
		return "", err
	}
	id, err := domain.AutomationDigest(o)
	if err != nil {
		return "", err
	}
	if err = tx.checkReadinessRevocations(ctx, id, o.Landing.Proof, p.GrantEvidence); err != nil {
		return "", err
	}
	binding, _, err := tx.bindReadiness(ctx, r)
	if err != nil {
		return "", err
	}
	data, err := readinessRecord(binding, string(landreadiness.Ready))
	if err != nil || domain.Digest(contentaddr.Sum(data)) != p.Advice {
		return "", ErrStaleWrite
	}
	events, err := tx.landingEvents(ctx, o)
	if err != nil {
		return "", err
	}
	if !slices.EqualFunc(events, p.Pushes, func(a, b domain.AutomationEvent) bool { return reflect.DeepEqual(a, b) }) {
		return "", ErrStaleWrite
	}
	if r.Occurrence != "" {
		if id != r.Occurrence {
			return "", ErrStaleWrite
		}
		var original domain.Digest
		if err = tx.tx.QueryRowContext(ctx, `SELECT json_extract(landing,'$.grant_evidence') FROM automation_occurrences WHERE id=?`, id).Scan(&original); err != nil {
			return "", err
		}
		if original != p.GrantEvidence {
			return "", ErrStaleWrite
		}
		if len(events) > 0 {
			if err = tx.CheckLandingContinuation(ctx, p); err != nil {
				return "", err
			}
		}
		return id, nil
	}
	if len(events) != 0 || r.Facts.Head != o.Event.Approval.Head {
		return "", ErrStaleWrite
	}
	return tx.beginAutomation(ctx, o, p.GrantEvidence)
}

func (tx *ReadTx) CheckLandingContinuation(ctx context.Context, p LandingProof) error {
	o, err := tx.AutomationOccurrence(ctx, p.Request.Occurrence)
	if err != nil {
		return err
	}
	s := o.Event.Scope
	if o.Landing == nil || len(p.Pushes) == 0 {
		return domain.ErrAutomationDenied
	}
	project, err := tx.GetProject(ctx, s.Project)
	if err != nil {
		return err
	}
	e := landingEpisode{
		occurrence: o, previous: o.Event.At, protected: p.Protected, policy: p.Bounds.Policy, trust: p.Bounds.Trust,
		base: domain.BaseRevision{Repo: project.Repo, RepositoryID: s.RepositoryID, BaseRef: strings.TrimPrefix(o.Landing.BaseRef, "refs/heads/")},
	}
	if b := o.Landing.Binding; b != nil {
		e.base.BaseRef = b.BaseRef
	}
	e.profile, err = tx.LatestTrustProfile(ctx, project.Repo)
	if err != nil {
		return err
	}
	e.controls, err = tx.AutomationControlHistory(ctx, s)
	if err != nil {
		return err
	}
	e.snapshot, err = tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return err
	}
	history, err := tx.LandingTransitions(ctx, p.Request.Occurrence)
	if err != nil {
		return err
	}
	if len(history) != len(p.Pushes) {
		return ErrStaleWrite
	}
	head := o.Event.Approval.Head
	for n, tr := range history {
		if tr.Predecessor != head || tr.Sequence != int64(n+1) || tr.HandBack != nil || tr.Rework || p.Pushes[n].Push == nil {
			return domain.ErrAutomationDenied
		}
		step, err := tx.PreviousLandingStep(ctx, tr)
		if err != nil {
			return err
		}
		for _, change := range step.Changes {
			if !importer.MatchesAllowlist(p.Allowed, change.Path) {
				return domain.ErrAutomationDenied
			}
		}
		if err = tx.checkLandingStep(ctx, &e, tr, step, p.Pushes[n]); err != nil {
			return err
		}
		if e.pending || e.bounds != p.Bounds {
			return domain.ErrAutomationDenied
		}
		head = tr.Head
	}
	if head != p.Request.Facts.Head {
		return ErrStaleWrite
	}
	return nil
}

func (tx *InternalTx) ConcludeLanding(ctx context.Context, id domain.Digest, merged bool) error {
	data, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	_, _, err = tx.RecordInbox(ctx, "landing/v1/concluded/"+string(id), "landing-refresh", data)
	return err
}

func (tx *ReadTx) landingConclusion(ctx context.Context, id domain.Digest) (concluded, merged bool, err error) {
	entry, err := tx.GetInbox(ctx, "landing/v1/concluded/"+string(id))
	if errors.Is(err, ErrNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	err = json.Unmarshal(entry.Payload, &merged)
	return true, merged, err
}

func (tx *ReadTx) LandingSettled(ctx context.Context, id domain.Digest, repo int64, pr int) (bool, error) {
	if _, merged, err := tx.landingConclusion(ctx, id); err != nil || merged {
		return merged, err
	}
	_, err := tx.LandingMerge(ctx, repo, pr)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
