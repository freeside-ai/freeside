package ward

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const cliHeldReviewHoldWindow = 30 * time.Minute

var (
	ErrCLIHeldHomeSigningIn = errors.New("a sign-in is changing the CLI-held home; launch again once it ends")
	ErrCLIHeldHomeMoved     = errors.New("the CLI-held home is no longer the generation admission recorded")
	ErrCLIHeldHomeWritable  = errors.New("another container mounts the CLI-held home writable")
)

type CLIHeldHomeGate interface {
	AuthStoreReadHolder
	AcquireCLIHeldHomeRead(
		ctx context.Context, home ReviewHome, identity domain.AuthIdentityID, kind domain.AntigravityCallKind,
		holder domain.InvocationID, now, expiresAt time.Time,
	) (domain.AuthStoreReadHold, error)
	GetCLIHeldHomeRead(
		ctx context.Context, home ReviewHome, identity domain.AuthIdentityID, kind domain.AntigravityCallKind,
		holder domain.InvocationID,
	) (domain.AuthStoreReadHold, error)
}

type cliHeldCredentialStrategy struct {
	lc *CodexReviewLifecycle
}

var _ credentialStrategy = cliHeldCredentialStrategy{}

func (s cliHeldCredentialStrategy) checkLaunchAdmission(
	_ context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec,
) error {
	if cfg.CLIHeldHome == nil {
		return fmt.Errorf("%w: a CLI-held review needs its home gate", ErrInvalidCodexReviewSpec)
	}
	if _, ok := s.lc.rt.(AttachedRuntime); !ok {
		return fmt.Errorf("%w: a CLI-held review needs an attaching runtime", ErrInvalidCodexReviewSpec)
	}
	if launch.Home == nil {
		return fmt.Errorf("%w: a CLI-held review needs its home", ErrInvalidCodexReviewSpec)
	}
	return launch.Home.validate()
}

func (s cliHeldCredentialStrategy) acquireLease(
	ctx context.Context, cfg CodexReviewConfig, launch CodexReviewLaunchSpec,
) (_ reviewAuthLease, retErr error) {
	if err := s.checkLaunchAdmission(ctx, cfg, launch); err != nil {
		return nil, err
	}
	home := *launch.Home
	owner, err := newOwnershipLabel()
	if err != nil {
		return nil, errors.New("mint CLI-held review read-hold holder")
	}
	holder := domain.InvocationID("review-" + launch.RunID + "-" + owner.Value)
	now := cfg.Now()
	hold, err := cfg.CLIHeldHome.AcquireCLIHeldHomeRead(
		ctx, home, launch.AuthIdentityID, domain.AntigravityCallReview, holder, now, now.Add(cliHeldReviewHoldWindow),
	)
	if err != nil {
		return nil, fmt.Errorf("take the CLI-held home for review %s: %w", launch.RunID, err)
	}
	lease := &cliHeldHomeLease{
		gate: cfg.CLIHeldHome, now: cfg.Now, home: home, kind: domain.AntigravityCallReview, hold: hold,
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, lease.release(context.WithoutCancel(ctx)))
		}
	}()
	attached := s.lc.rt.(AttachedRuntime)
	if err := refuseHomeMountedWritable(ctx, attached, home.Volume); err != nil {
		return nil, err
	}
	if err := CheckAntigravityRunSettings(ctx, AntigravityHome{
		Runtime: attached, Image: launch.Image, Volume: home.Volume,
	}); err != nil {
		return nil, fmt.Errorf("check the CLI-held home's settings for review %s: %w", launch.RunID, err)
	}
	return lease, nil
}

func refuseHomeMountedWritable(ctx context.Context, rt Runtime, volume string) error {
	containers, err := rt.ListContainers(ctx)
	if err != nil {
		return fmt.Errorf("list containers to check the CLI-held home is not being written: %w", err)
	}
	for _, c := range containers {
		rep, err := rt.Inspect(ctx, c.ID)
		if err != nil {
			return fmt.Errorf("inspect a container to check the CLI-held home is not being written: %w", err)
		}
		for _, m := range rep.Mounts {
			if m.Source == volume && !m.ReadOnly {
				return fmt.Errorf("%w: container %q", ErrCLIHeldHomeWritable, c.ID)
			}
		}
	}
	return nil
}

type cliHeldHomeLease struct {
	gate CLIHeldHomeGate
	now  func() time.Time
	home ReviewHome
	kind domain.AntigravityCallKind
	hold domain.AuthStoreReadHold

	mu       sync.Mutex
	released bool
}

var _ reviewAuthLease = (*cliHeldHomeLease)(nil)

func (l *cliHeldHomeLease) verifyStillAdmissible(ctx context.Context) error {
	current, err := l.gate.GetCLIHeldHomeRead(ctx, l.home, l.hold.AuthIdentityID, l.kind, l.hold.Holder)
	if err != nil {
		return fmt.Errorf("recheck the CLI-held home before start: %w", err)
	}
	if !current.AcquiredAt.Equal(l.hold.AcquiredAt) || !current.HeldAt(l.now()) {
		return fmt.Errorf("the CLI-held home's read hold ended before start: %w", ErrLeaseWindowEnded)
	}
	return nil
}

func (l *cliHeldHomeLease) reserveStartAdmission(
	ctx context.Context,
) (context.Context, context.CancelFunc, error) {
	wallNow := time.Now()
	now := l.now()
	remaining := l.hold.ExpiresAt.Sub(now)
	if !l.hold.HeldAt(now) || remaining <= 0 {
		return nil, nil, fmt.Errorf("the CLI-held home's read hold ended before start: %w", ErrLeaseWindowEnded)
	}
	startCtx, cancel := context.WithDeadline(ctx, wallNow.Add(remaining))
	return startCtx, cancel, nil
}

func (l *cliHeldHomeLease) release(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return nil
	}
	err := l.gate.ReleaseRead(ctx, l.hold.AuthIdentityID, l.hold.Holder, l.hold.AcquiredAt, l.now())
	if err != nil && !errors.Is(err, ErrLeaseWindowEnded) {
		return fmt.Errorf("release the CLI-held home's read hold: %w", err)
	}
	l.released = true
	return nil
}
