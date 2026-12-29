package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type ReadinessAdmission struct {
	Snapshot, InstalledBuild, Decision domain.Digest
	Replaces                           domain.Digest
}

type ReadinessRequest struct {
	Scope      domain.AutomationScope
	PR         int
	Tip        string
	Occurrence domain.Digest
	Admission  ReadinessAdmission
	Facts      landreadiness.Facts
}

type readinessBinding struct {
	Scope                     domain.AutomationScope
	PR                        int
	Head, Tip                 string
	Occurrence                domain.Digest
	ControlRevision           int64
	Admission                 ReadinessAdmission
	Evaluator, Program, Input domain.Digest
}

type ReadinessResult struct {
	Advice   landreadiness.Advice
	Evidence domain.Digest
}

type ReadinessObservation func(context.Context) (ReadinessRequest, error)

func (s *Store) EvaluateReadiness(ctx context.Context, current ReadinessObservation) (ReadinessResult, error) {
	return s.evaluateReadiness(ctx, current, landreadiness.Input.Evaluate)
}

func (s *Store) evaluateReadiness(ctx context.Context, current ReadinessObservation, run func(landreadiness.Input, context.Context) (landreadiness.Advice, error)) (ReadinessResult, error) {
	before, err := current(ctx)
	if err != nil {
		return ReadinessResult{}, err
	}
	var input landreadiness.Input
	var binding readinessBinding
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		binding, input, err = tx.bindReadiness(ctx, before)
		return err
	}); err != nil {
		return ReadinessResult{}, err
	}
	advice, problem := run(input, ctx)
	disposition := string(advice.Decision)
	if problem != nil {
		disposition = "failed"
		advice = landreadiness.Advice{}
	}
	after, err := current(ctx)
	if err != nil {
		return ReadinessResult{}, err
	}
	var evidence domain.Digest
	err = s.WriteInternal(ctx, func(tx *InternalTx) error {
		checked, _, err := tx.bindReadiness(ctx, after)
		if err != nil {
			return err
		}
		if checked != binding {
			return ErrStaleWrite
		}
		evidence, err = tx.saveReadiness(ctx, binding, disposition)
		return err
	})
	if err != nil {
		return ReadinessResult{}, err
	}
	return ReadinessResult{Advice: advice, Evidence: evidence}, problem
}

func (tx *ReadTx) bindReadiness(ctx context.Context, r ReadinessRequest) (readinessBinding, landreadiness.Input, error) {
	var empty readinessBinding
	if r.Scope.Validate() != nil || r.Scope.Role != domain.LandApprovedPRs || r.PR < 1 || !pathfold.ValidSHA1Hex(r.Tip) ||
		!contentaddr.Valid(string(r.Admission.Decision)) {
		return empty, landreadiness.Input{}, domain.ErrAutomationDenied
	}
	c, err := tx.AutomationControl(ctx, r.Scope)
	if err != nil {
		return empty, landreadiness.Input{}, err
	}
	if !c.Enabled || c.Paused {
		return empty, landreadiness.Input{}, domain.ErrAutomationDenied
	}
	var p domain.AutomationSnapshot
	var pushes []string
	if r.Occurrence == "" {
		p, err = tx.LastAutomationSnapshot(ctx, r.Scope)
	} else {
		p, pushes, err = tx.retryReadiness(ctx, r)
	}
	if err != nil {
		return empty, landreadiness.Input{}, err
	}
	pin, err := domain.AutomationDigest(p)
	if err != nil || !p.Matches(c) || pin != r.Admission.Snapshot || p.Build != r.Admission.InstalledBuild ||
		p.Facts != landreadiness.Schema || p.Evaluator != landreadiness.Evaluator() {
		return empty, landreadiness.Input{}, domain.ErrAutomationDenied
	}
	if err := tx.admitReadiness(ctx, p, r.Admission); err != nil {
		return empty, landreadiness.Input{}, err
	}
	input, err := r.Facts.Encode(pushes)
	if err != nil {
		return empty, landreadiness.Input{}, err
	}
	return readinessBinding{
		Scope: r.Scope, PR: r.PR, Head: r.Facts.Head, Tip: r.Tip, Occurrence: r.Occurrence,
		ControlRevision: c.Revision, Admission: r.Admission, Evaluator: p.Evaluator, Program: landreadiness.Program, Input: input.Digest(),
	}, input, nil
}

func (tx *ReadTx) admitReadiness(ctx context.Context, p domain.AutomationSnapshot, a ReadinessAdmission) error {
	if a.Replaces != "" {
		old, err := tx.AutomationSnapshot(ctx, a.Replaces)
		if err != nil || old.Holder.Scope != p.Holder.Scope || old.Revision >= p.Revision || old.Build == p.Build {
			return domain.ErrAutomationDenied
		}
	}
	if err := tx.checkReadinessRevocations(ctx, a.Decision, landreadiness.Program, landreadiness.Integration); err != nil {
		return err
	}
	if p.Guidance == nil {
		return tx.guidanceAuthority(ctx, p)
	}
	g, err := tx.guidanceState(ctx, p.Holder.Scope)
	if err != nil {
		return err
	}
	if g.policy.Integration != landreadiness.Integration {
		return domain.ErrAutomationDenied
	}
	return tx.checkGuidance(ctx, p)
}

func (tx *ReadTx) checkReadinessRevocations(ctx context.Context, subjects ...domain.Digest) error {
	for _, id := range subjects {
		revoked, err := tx.AutomationRevoked(ctx, id)
		if err != nil {
			return err
		}
		if revoked {
			return domain.ErrAutomationDenied
		}
	}
	return nil
}

func (tx *ReadTx) retryReadiness(ctx context.Context, r ReadinessRequest) (domain.AutomationSnapshot, []string, error) {
	var empty domain.AutomationSnapshot
	o, err := tx.AutomationOccurrence(ctx, r.Occurrence)
	if err != nil {
		return empty, nil, err
	}
	if o.Landing == nil || o.Event.Scope != r.Scope || o.Event.PR != r.PR || o.Snapshot != r.Admission.Snapshot ||
		o.Landing.BaseRef != "refs/heads/"+r.Facts.BaseBranch {
		return empty, nil, domain.ErrAutomationDenied
	}
	if err := tx.checkReadinessRevocations(ctx, r.Occurrence, o.Landing.Proof); err != nil {
		return empty, nil, err
	}
	transitions, err := tx.LandingTransitions(ctx, r.Occurrence)
	if err != nil {
		return empty, nil, err
	}
	head, handBack := landingState(o, transitions)
	if head != r.Facts.Head || handBack != nil {
		return empty, nil, ErrStaleWrite
	}
	progress, err := tx.AutomationProgress(ctx, r.Scope)
	if err != nil {
		return empty, nil, err
	}
	events, err := queryAll(ctx, tx.tx, scanAutomation[domain.AutomationEvent],
		`SELECT id,body FROM automation_events WHERE repository=? AND role=? AND pr=? AND position>=?
AND NOT (project=? AND event_id=?) ORDER BY position,event_id`,
		r.Scope.RepositoryID, r.Scope.Role, r.PR, o.Event.Position, r.Scope.Project, o.Event.ID)
	if err != nil {
		return empty, nil, err
	}
	if len(events) != len(transitions) || len(progress.Gaps) > 0 || progress.Cutoff >= o.Event.Position {
		return empty, nil, ErrStaleWrite
	}
	if err := tx.checkAutomationBinding(ctx, o, head); err != nil {
		return empty, nil, err
	}
	p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return empty, nil, err
	}
	var pushes []string
	position := o.Event.Position
	for i, event := range events {
		tr := transitions[i]
		if event.Scope != r.Scope || event.Position <= position || event.Position > progress.Through || event.Push == nil || tr.ActorID != p.Holder.BotID ||
			*event.Push != (domain.AutomationPush{Before: tr.Predecessor, After: tr.Head, ActorID: tr.ActorID}) {
			return empty, nil, ErrStaleWrite
		}
		position = event.Position
		e := domain.AutomationEffect{
			Occurrence: r.Occurrence, Action: domain.UpdatePRRef, Head: tr.Predecessor,
			Update: &domain.AutomationRefUpdate{Ref: o.Landing.HeadRef, NewHead: tr.Head},
		}
		key, err := e.Key()
		if err != nil {
			return empty, nil, err
		}
		attempts, err := tx.AutomationAttempts(ctx, key)
		if err != nil {
			return empty, nil, err
		}
		if len(attempts) == 0 {
			return empty, nil, ErrStaleWrite
		}
		last := attempts[len(attempts)-1]
		payload, err := domain.AutomationDigest(e)
		if err != nil {
			return empty, nil, err
		}
		evidence, err := domain.AutomationDigest(event)
		if err != nil {
			return empty, nil, err
		}
		receipt := last.Receipt
		if last.Intent.Payload != payload || event.At.Before(last.Intent.Started) || receipt == nil || receipt.Landing == nil ||
			receipt.Landing.Evidence != evidence || !receipt.Matches(last.Intent, e) {
			return empty, nil, ErrStaleWrite
		}
		pushes = append(pushes, tr.Head)
	}
	return p, pushes, nil
}

func readinessRecord(b readinessBinding, disposition string) ([]byte, error) {
	return json.Marshal(struct {
		readinessBinding
		Disposition string
	}{b, disposition})
}

func (tx *InternalTx) saveReadiness(ctx context.Context, b readinessBinding, disposition string) (domain.Digest, error) {
	data, err := readinessRecord(b, disposition)
	if err != nil {
		return "", err
	}
	id := contentaddr.Sum(data)
	if b.Occurrence != "" {
		a := domain.AutomationAdvice{CallID: domain.InvocationID("readiness-" + rand.Text()), Occurrence: b.Occurrence, Facts: b.Input, Proposal: string(data), Judgment: disposition}
		return domain.Digest(id), tx.RecordAutomationAdvice(ctx, a)
	}
	vault, err := tx.guidanceVault(ctx)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(filepath.Dir(string(vault)), "automation-readiness")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, contentaddr.Hex(id))
	if err := atomicfile.WriteFileNoReplace(path, data, 0o600); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return "", err
		}
		defer func() { _ = root.Close() }()
		existing, err := root.ReadFile(contentaddr.Hex(id))
		if err != nil || contentaddr.Sum(existing) != id {
			return "", domain.ErrAutomationDenied
		}
	}
	return domain.Digest(id), nil
}
