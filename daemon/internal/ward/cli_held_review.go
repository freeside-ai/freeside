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
	AcquireCLIHeldHomeRead(
		ctx context.Context, home ReviewHome, identity domain.AuthIdentityID, kind domain.AntigravityCallKind,
		holder domain.InvocationID, now, expiresAt time.Time,
	) (domain.CLIHeldHomeHold, error)
	GetCLIHeldHomeRead(
		ctx context.Context, home ReviewHome, identity domain.AuthIdentityID, kind domain.AntigravityCallKind,
		holder domain.InvocationID,
	) (domain.CLIHeldHomeHold, error)
	ReleaseCLIHeldHomeRead(ctx context.Context, hold domain.CLIHeldHomeHold, releasedAt time.Time) error
	RecordCLIHeldHomeLapse(ctx context.Context, home ReviewHome, observedAt time.Time) error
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
	lease, err := takeCLIHeldHome(ctx, cfg.CLIHeldHome, cfg.Now, home, launch.AuthIdentityID,
		domain.AntigravityCallReview, holder, cliHeldReviewHoldWindow)
	if err != nil {
		return nil, fmt.Errorf("take the CLI-held home for review %s: %w", launch.RunID, err)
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
	gate     CLIHeldHomeGate
	now      func() time.Time
	home     ReviewHome
	identity domain.AuthIdentityID
	kind     domain.AntigravityCallKind
	hold     domain.CLIHeldHomeHold
	until    time.Time

	mu       sync.Mutex
	released bool
}

var _ reviewAuthLease = (*cliHeldHomeLease)(nil)

func takeCLIHeldHome(
	ctx context.Context, gate CLIHeldHomeGate, now func() time.Time, home ReviewHome, identity domain.AuthIdentityID,
	kind domain.AntigravityCallKind, holder domain.InvocationID, window time.Duration,
) (*cliHeldHomeLease, error) {
	at := now()
	until := at.Add(window)
	hold, err := gate.AcquireCLIHeldHomeRead(ctx, home, identity, kind, holder, at, until)
	if err != nil {
		return nil, err
	}
	return &cliHeldHomeLease{
		gate: gate, now: now, home: home, identity: identity, kind: kind, hold: hold, until: until,
	}, nil
}

func (l *cliHeldHomeLease) verifyStillAdmissible(ctx context.Context) error {
	current, err := l.gate.GetCLIHeldHomeRead(ctx, l.home, l.identity, l.kind, l.hold.Holder)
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
	remaining := l.until.Sub(now)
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
	err := l.gate.ReleaseCLIHeldHomeRead(ctx, l.hold, l.now())
	if err != nil && !errors.Is(err, ErrLeaseWindowEnded) {
		return fmt.Errorf("release the CLI-held home's read hold: %w", err)
	}
	l.released = true
	return nil
}
