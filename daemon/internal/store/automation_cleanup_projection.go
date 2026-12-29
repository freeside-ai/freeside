package store

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	cp "github.com/freeside-ai/freeside/daemon/internal/cleanupprojection"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type projectionReceipt struct {
	Occurrence, Snapshot, Evaluator, Release, Interpreter domain.Digest
	Guidance, Integration, Input, Result, RestoredFrom    domain.Digest
	Tracker                                               int
	Disposition                                           string
	At                                                    time.Time
}

func (r projectionReceipt) save(vault string) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	dir := filepath.Join(vault, "projections", contentaddr.Hex(string(r.Occurrence)))
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := filepath.Join(dir, contentaddr.Hex(contentaddr.Sum(data)))
	if err = atomicfile.WriteFileNoReplace(name, data, 0o600); !errors.Is(err, fs.ErrExist) {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	prior, err := root.ReadFile(filepath.Base(name))
	if err != nil || contentaddr.Sum(prior) != contentaddr.Sum(data) {
		return ErrImmutableConflict
	}
	return nil
}

func (tx *ReadTx) checkProjection(ctx context.Context, r *projectionReceipt, in cp.Input) error {
	o, err := tx.AutomationOccurrence(ctx, r.Occurrence)
	if err != nil {
		return err
	}
	r.Snapshot = o.Snapshot
	p, err := tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return err
	}
	r.Evaluator = p.Evaluator
	scope := o.Event.Scope
	if o.Event.Kind != domain.MergeObserved || scope.Role != domain.MergeCleanup || p.Holder.Scope != scope || p.Evaluator != cp.Release ||
		!strings.EqualFold(o.Event.Merge.Repo, in.Repository) || !in.MatchesMerge(o.Event.PR, o.Cleanup.ClosingIssues) {
		return domain.ErrAutomationDenied
	}
	project, err := tx.GetProject(ctx, scope.Project)
	if err != nil {
		return err
	}
	if project.RepositoryID != scope.RepositoryID || !strings.EqualFold(project.Repo, in.Repository) {
		return domain.ErrAutomationDenied
	}
	pin, err := tx.PinnedGuidance(ctx, r.Occurrence)
	if err != nil {
		return err
	}
	if pin == nil {
		return domain.ErrAutomationDenied
	}
	r.Guidance = pin.Digest
	g, err := tx.guidanceState(ctx, scope)
	if err != nil {
		return err
	}
	r.Integration = g.policy.Integration
	if r.Integration != cp.Integration || g.current.Evaluator != cp.Release {
		return domain.ErrAutomationDenied
	}
	for _, subject := range []domain.Digest{cp.Interpreter, cp.Integration} {
		revoked, err := tx.AutomationRevoked(ctx, subject)
		if err != nil {
			return err
		}
		if revoked {
			return domain.ErrAutomationDenied
		}
	}
	if r.RestoredFrom != "" {
		old, err := tx.AutomationSnapshot(ctx, r.RestoredFrom)
		if err != nil {
			return err
		}
		if old.Holder != p.Holder || old.Revision >= p.Revision || old.Evaluator != p.Evaluator || old.Guidance == nil {
			return domain.ErrAutomationDenied
		}
	}
	return nil
}

func (s *Store) ProjectCleanup(ctx context.Context, occurrence domain.Digest, in cp.Input, restoredFrom domain.Digest) (cp.Advice, error) {
	return s.projectCleanup(ctx, occurrence, in, restoredFrom, cp.Project)
}

func (s *Store) projectCleanup(ctx context.Context, occurrence domain.Digest, in cp.Input, restoredFrom domain.Digest, evaluate func(context.Context, cp.Input) (cp.Advice, error)) (cp.Advice, error) {
	if !contentaddr.Valid(string(occurrence)) || (restoredFrom != "" && !contentaddr.Valid(string(restoredFrom))) {
		return cp.Advice{}, domain.ErrAutomationDenied
	}
	r := projectionReceipt{Occurrence: occurrence, Release: cp.Release, Interpreter: cp.Interpreter, Tracker: in.Tracker, RestoredFrom: restoredFrom, Disposition: "held"}
	var vault string
	check := func(tx *ReadTx) error {
		v, err := tx.guidanceVault(ctx)
		if err != nil {
			return err
		}
		vault = string(v)
		digest, err := in.Digest()
		if err != nil {
			return err
		}
		if r.Input != "" && digest != r.Input {
			return ErrStaleWrite
		}
		r.Input = digest
		return tx.checkProjection(ctx, &r, in)
	}
	var a cp.Advice
	err := s.Read(ctx, check)
	if err == nil {
		a, err = evaluate(ctx, in)
		if err == nil && a.Input != r.Input {
			err = ErrStaleWrite
		}
		if err == nil {
			err = s.Read(ctx, check)
		}
	}
	if vault == "" {
		return cp.Advice{}, err
	}
	if err == nil {
		r.Result, err = domain.AutomationDigest(a)
		if err == nil {
			switch {
			case a.Closed:
				r.Disposition = "closed"
			case a.Changed:
				r.Disposition = "changed"
			default:
				r.Disposition = "unchanged"
			}
		}
	}
	r.At = time.Now().UTC()
	if err = errors.Join(err, r.save(vault), ctx.Err()); err != nil {
		return cp.Advice{}, err
	}
	return a, nil
}
