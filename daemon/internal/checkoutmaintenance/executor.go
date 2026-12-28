package checkoutmaintenance

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Binding struct {
	Registration                               domain.MaintenanceRegistration
	Root, Clone, Tree, Admin                   string
	RootID, CloneID, CommonID, TreeID, AdminID os.FileInfo
	Disposable                                 func(string) bool
}

type Lease struct {
	Binding
	Check   func() (Proof, error)
	Release func()
}

type Proof struct {
	Registration              domain.MaintenanceRegistration
	Account                   string
	UID                       int
	Exclusive, Unreused, Keep bool
}

type Executor struct {
	Acquire func(context.Context, domain.MaintenanceRegistration, *domain.MaintenanceApply) (*Lease, error)
}

var denied = domain.ErrAutomationDenied

type session struct {
	*Lease
	ctx           context.Context
	root          *os.Root
	common, admin string
	local         *repository
}

func (e Executor) run(ctx context.Context, reg domain.MaintenanceRegistration, a *domain.MaintenanceApply, fn func(*session) error) error {
	if e.Acquire == nil || reg.Scope.UID <= 0 {
		return denied
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	l, err := e.Acquire(ctx, reg, a)
	if err != nil {
		return err
	}
	if l == nil || l.Release == nil {
		return denied
	}
	defer l.Release()
	if l.Registration != reg || l.Check == nil || !l.validPaths() {
		return denied
	}
	root, err := os.OpenRoot(l.Root)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	lease := *l
	s := &session{Lease: &lease, ctx: ctx, root: root, common: l.Clone + "/.git", admin: l.Clone + "/.git/worktrees/" + l.Admin}
	if _, err = s.validate(); err != nil {
		return err
	}
	local, err := newRepository(ctx)
	if err != nil {
		return err
	}
	defer local.close()
	s.local = local
	if err = s.snapshot(); err != nil {
		return err
	}
	return fn(s)
}

func (e Executor) Inspect(ctx context.Context, p domain.MaintenanceProbe) (out domain.MaintenanceInspection, err error) {
	if (domain.MaintenanceRequest{Scope: p.Registration.Scope, Inspect: &p}).Validate() != nil {
		return out, denied
	}
	err = e.run(ctx, p.Registration, nil, func(s *session) error {
		var err error
		if out.Head, err = s.ref(p.HeadRef); err != nil {
			return err
		}
		if out.Base, err = s.ref(p.BaseRef); err != nil {
			return err
		}
		out.TargetPresent, err = s.local.commit(p.Target)
		return err
	})
	return out, err
}

func (e Executor) HasPrerequisites(ctx context.Context, r domain.MaintenanceRegistration, oids []string) (bool, error) {
	err := e.run(ctx, r, nil, func(s *session) error { return s.local.require(oids...) })
	if errors.Is(err, errMissing) {
		return false, nil
	}
	return err == nil, err
}

func (e Executor) CompareAndApply(ctx context.Context, a domain.MaintenanceApply, data []byte) (domain.MaintenanceOutcome, error) {
	out := domain.MaintenanceOutcome{Attempt: a.Attempt, Payload: a.Intent.Payload, Status: domain.MaintenancePreserved}
	if a.Validate() != nil || !(domain.MaintenanceRequest{Apply: &a}).Bundle().Matches(data) {
		return out, denied
	}
	m := a.Effect.Maintenance
	err := e.run(ctx, m.Registration, &a, func(s *session) error {
		already, err := s.apply(a.Effect, data)
		if err != nil {
			return err
		}
		if err = s.observe(a.Effect); err != nil {
			return err
		}
		out.Status = domain.MaintenanceCompleted
		if already {
			out.Status = domain.MaintenanceAlreadyComplete
		}
		if m.Base == nil {
			out.Absent = true
		} else {
			out.ResultOID = m.Base.Target
		}
		out.Evidence, err = domain.AutomationDigest(out)
		return err
	})
	return out, err
}

func (s *session) apply(e domain.AutomationEffect, data []byte) (bool, error) {
	m := e.Maintenance
	if e.Action == domain.RemoveCheckout {
		present, err := s.validate()
		if err != nil || !present {
			return !present, err
		}
		if err = s.clean(m.HeadRef, e.Head); err != nil {
			return false, err
		}
		if err = s.root.RemoveAll(s.Tree); err != nil {
			return false, err
		}
		if err = s.check(); err != nil {
			return false, err
		}
		if !s.pinned(s.admin, s.AdminID) {
			return false, denied
		}
		return false, s.root.RemoveAll(s.admin)
	}
	ref := *e.Branch
	current, err := s.ref(ref)
	if err != nil {
		return false, err
	}
	if err = s.idle(ref); err != nil {
		return false, err
	}
	if b := m.Base; b != nil {
		if current.OID != b.Old && current.OID != b.Target {
			return false, denied
		}
		if err = s.fastForward(m, data); err != nil {
			return false, err
		}
		if current.OID == b.Target {
			return true, nil
		}
		return false, s.change(ref, b.Old, b.Target)
	}
	if current.Absent {
		return true, nil
	}
	return false, s.change(ref, e.Head, "")
}

func (s *session) observe(e domain.AutomationEffect) error {
	present, err := s.validate()
	if err != nil {
		return err
	}
	if e.Action == domain.RemoveCheckout {
		if present {
			return denied
		}
		return nil
	}
	ref, err := s.ref(*e.Branch)
	if err != nil {
		return err
	}
	if b := e.Maintenance.Base; b != nil {
		if ref.OID != b.Target {
			return denied
		}
	} else if !ref.Absent {
		return denied
	}
	return nil
}
