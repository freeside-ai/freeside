package daemoncompose

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	antigravityCallWindow     = 10 * time.Minute
	antigravityUntilReleased  = time.Duration(0)
	antigravityHoldTeardown   = time.Minute
	antigravityReEnrollAdvice = "sign in again with `freesided auth re-enroll`"
)

var errAntigravityHoldEnded = errors.New("the window that held the Antigravity sign-in ended during the call")

type antigravitySignIn struct {
	enrollment domain.ClientEnrollmentID
	identity   domain.AuthIdentityID
	host       domain.ExecutionHostID
	generation int
}

func (s antigravitySignIn) approvedHome(
	ctx context.Context, tx *store.ReadTx, kind domain.AntigravityCallKind,
) (cordon.AntigravityHome, error) {
	if err := tx.RequireAntigravityCallApproved(ctx, s.enrollment, s.host, s.generation, kind); err != nil {
		return cordon.AntigravityHome{}, err
	}
	enrollment, err := tx.GetClientEnrollment(ctx, s.enrollment)
	if err != nil {
		return cordon.AntigravityHome{}, err
	}
	if enrollment.AuthIdentityID != s.identity {
		return cordon.AntigravityHome{}, fmt.Errorf("enrollment %s belongs to identity %s, not %s: %w",
			enrollment.ID, enrollment.AuthIdentityID, s.identity, domain.ErrEnrollmentPairing)
	}
	generation, err := tx.GetEnrollmentGeneration(ctx, s.enrollment, s.generation)
	if err != nil {
		return cordon.AntigravityHome{}, err
	}
	home, err := cordon.ParseAntigravityHome(generation.AuthStoreVolume)
	if err != nil {
		return cordon.AntigravityHome{}, fmt.Errorf("sign-in %d of enrollment %s was made before the cordon held it; %s: %w",
			s.generation, s.enrollment, antigravityReEnrollAdvice, err)
	}
	return home, nil
}

type antigravityHold struct {
	domain.CLIHeldHomeHold
	kind domain.AntigravityCallKind
	home cordon.AntigravityHome
}

type antigravityHomes struct {
	store *store.Store
	now   func() time.Time
}

func (h antigravityHomes) acquire(
	ctx context.Context, signIn antigravitySignIn, kind domain.AntigravityCallKind,
	holder domain.InvocationID, window time.Duration,
) (antigravityHold, error) {
	hold := antigravityHold{kind: kind}
	err := h.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		if hold.home, err = signIn.approvedHome(ctx, &tx.ReadTx, kind); err != nil {
			return err
		}
		now := h.now()
		var expiresAt *time.Time
		if window != antigravityUntilReleased {
			expiresAt = new(now.Add(window))
		}
		hold.CLIHeldHomeHold, err = tx.AcquireCLIHeldHomeHold(
			ctx, signIn.enrollment, signIn.host, signIn.generation, holder, now, expiresAt)
		return err
	})
	var signingIn *store.HomeLeaseHeldError
	if errors.As(err, &signingIn) {
		return antigravityHold{}, fmt.Errorf("a sign-in is changing the Antigravity home; launch again once it ends: %w", err)
	}
	if err != nil {
		return antigravityHold{}, err
	}
	return hold, nil
}

func eachAntigravityEnrollment(
	ctx context.Context, tx *store.ReadTx, visit func(domain.AuthIdentity, domain.ClientEnrollment) error,
) error {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return err
	}
	for _, identity := range identities {
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return err
		}
		for _, enrollment := range enrollments {
			if enrollment.HarnessClient != domain.HarnessClientAntigravityCLI {
				continue
			}
			if err := visit(identity, enrollment); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h antigravityHomes) approvedOn(
	ctx context.Context, host domain.ExecutionHostID, kind domain.AntigravityCallKind,
) (approved bool, _ error) {
	err := h.store.Read(ctx, func(tx *store.ReadTx) error {
		return eachAntigravityEnrollment(ctx, tx, func(identity domain.AuthIdentity, enrollment domain.ClientEnrollment) error {
			if approved || !identity.Enabled {
				return nil
			}
			_, err := tx.AntigravityCallApproved(ctx, enrollment.ID, host, kind)
			if errors.Is(err, domain.ErrAntigravityCallNotApproved) || errors.Is(err, domain.ErrNoAntigravitySignIn) {
				return nil
			}
			approved = err == nil
			return err
		})
	})
	return approved, err
}

func (h antigravityHomes) confirm(ctx context.Context, hold antigravityHold, signedOut bool) error {
	if signedOut {
		refused := fmt.Errorf("%w on host %s; %s",
			cordon.ErrAntigravitySignedOut, hold.ExecutionHostID, antigravityReEnrollAdvice)
		return errors.Join(refused, h.recordSignedOut(ctx, hold.EnrollmentID, hold.Generation))
	}
	return h.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.RequireAntigravityCallApproved(
			ctx, hold.EnrollmentID, hold.ExecutionHostID, hold.Generation, hold.kind); err != nil {
			return err
		}
		held, err := tx.GetCLIHeldHomeHold(ctx, hold.EnrollmentID, hold.ExecutionHostID, hold.Holder)
		if err != nil {
			return err
		}
		if !held.AcquiredAt.Equal(hold.AcquiredAt) || !held.HeldAt(h.now()) {
			return errAntigravityHoldEnded
		}
		return nil
	})
}

func (h antigravityHomes) recordSignedOut(
	ctx context.Context, enrollment domain.ClientEnrollmentID, generation int,
) error {
	return h.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordSignInLapse(ctx, domain.SignInLapse{
			EnrollmentID: enrollment, Generation: generation, ObservedAt: h.now(),
		})
	})
}

func (h antigravityHomes) release(ctx context.Context, hold antigravityHold) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), antigravityHoldTeardown)
	defer cancel()
	err := h.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseCLIHeldHomeHold(
			ctx, hold.EnrollmentID, hold.ExecutionHostID, hold.Holder, hold.AcquiredAt, h.now())
	})
	if errors.Is(err, store.ErrReadHoldNotHeld) || errors.Is(err, store.ErrLeaseWindowRegresses) {
		return nil
	}
	return err
}

func (h antigravityHomes) releaseHolder(
	ctx context.Context, enrollment domain.ClientEnrollmentID, host domain.ExecutionHostID, holder domain.InvocationID,
) error {
	var held domain.CLIHeldHomeHold
	err := h.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		held, err = tx.GetCLIHeldHomeHold(ctx, enrollment, host, holder)
		return err
	})
	if errors.Is(err, store.ErrNotFound) || err == nil && held.ReleasedAt != nil {
		return nil
	}
	if err != nil {
		return err
	}
	return h.release(ctx, antigravityHold{CLIHeldHomeHold: held})
}

type antigravityCaller struct {
	homes  antigravityHomes
	gates  func() map[domain.ExecutionHostID]*cordonGate
	logger *slog.Logger
}

func newAntigravityCaller(
	st *store.Store, gates func() map[domain.ExecutionHostID]*cordonGate, logger *slog.Logger,
) antigravityCaller {
	return antigravityCaller{
		homes: antigravityHomes{store: st, now: func() time.Time { return time.Now().UTC() }},
		gates: gates, logger: logger,
	}
}

func (c antigravityCaller) call(
	ctx context.Context, signIn antigravitySignIn, kind domain.AntigravityCallKind, operation cordon.AntigravityOperation,
) (answer cordon.AntigravityAnswer, err error) {
	gate := c.gates()[signIn.host]
	if gate == nil {
		return cordon.AntigravityAnswer{}, fmt.Errorf("no cordon is running on host %s", signIn.host)
	}
	if err := gate.refuseLost(ctx); err != nil {
		return cordon.AntigravityAnswer{}, err
	}
	if err := gate.probe(ctx, domain.BackendCordonedHostProcess); err != nil {
		return cordon.AntigravityAnswer{}, err
	}
	hold, err := c.homes.acquire(ctx, signIn, kind,
		domain.InvocationID(string(kind)+"-"+rand.Text()), antigravityCallWindow)
	if err != nil {
		return cordon.AntigravityAnswer{}, err
	}
	defer func() {
		if mayStillRun(err) {
			return
		}
		if releaseErr := c.homes.release(ctx, hold); releaseErr != nil {
			c.logger.Warn("release the Antigravity home", "enrollment", signIn.enrollment,
				"host", signIn.host, "error", releaseErr)
		}
	}()
	callCtx, cancel := context.WithTimeout(ctx, antigravityCallWindow)
	defer cancel()
	answer, err = gate.antigravityCall(callCtx, cordon.AntigravityCallRequest{
		Home: hold.home, Operation: operation, RequireProof: true,
	})
	signedOut := answer.SignedOut || errors.Is(err, cordon.ErrAntigravitySignedOut)
	if err != nil && !signedOut {
		return cordon.AntigravityAnswer{}, err
	}
	if err := c.homes.confirm(ctx, hold, signedOut); err != nil {
		return cordon.AntigravityAnswer{}, err
	}
	return answer, nil
}

func mayStillRun(err error) bool {
	return slices.ContainsFunc([]error{
		cordon.ErrRunEndUnproven, cordon.ErrDetached, errHostLostMidWait, cordonhost.ErrAnswerLost, cordonhost.ErrProtocol,
	}, func(unproved error) bool { return errors.Is(err, unproved) })
}

func (g *cordonGate) antigravityCall(
	ctx context.Context, req cordon.AntigravityCallRequest,
) (cordon.AntigravityAnswer, error) {
	answer, err := untilHostLost(ctx, g, func() (cordon.AntigravityAnswer, error) {
		return g.backend.AntigravityCall(ctx, req)
	})
	if err != nil && !errors.Is(err, errHostLostMidWait) && !errors.Is(err, cordon.ErrAntigravitySignedOut) {
		if settleErr := g.settle(ctx, domain.BackendCordonedHostProcess, err); settleErr != nil {
			g.logger.Warn("settle the host's proof condition after a failed Antigravity call", "error", settleErr)
		}
	}
	return answer, err
}

type antigravityUsageCollector struct{ antigravityCaller }

var _ runnerio.UsageCollector = antigravityUsageCollector{}

func (c antigravityUsageCollector) CollectUsage(
	ctx context.Context, request runnerio.UsageCollectionRequest,
) (runnerio.UsageCollection, error) {
	collection, err := c.collect(ctx, request)
	if err != nil {
		c.logger.Warn("Antigravity usage collection failed", "enrollment", request.Enrollment.ID, "error", err)
	}
	return collection, err
}

func (c antigravityUsageCollector) collect(
	ctx context.Context, request runnerio.UsageCollectionRequest,
) (runnerio.UsageCollection, error) {
	if request.Enrollment.HarnessClient != domain.HarnessClientAntigravityCLI {
		return runnerio.UsageCollection{}, fmt.Errorf("enrollment %s is not an Antigravity enrollment", request.Enrollment.ID)
	}
	var generation domain.EnrollmentGeneration
	if err := c.homes.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		generation, err = tx.GetEnrollmentGeneration(ctx, request.Enrollment.ID, request.Generation)
		return err
	}); err != nil {
		return runnerio.UsageCollection{}, fmt.Errorf("find the Antigravity sign-in for a usage reading: %w", err)
	}
	answer, err := c.call(ctx, antigravitySignIn{
		enrollment: request.Enrollment.ID, identity: request.Enrollment.AuthIdentityID,
		host: generation.ExecutionHostID, generation: generation.Ordinal,
	}, domain.AntigravityCallUsageReading, cordon.AntigravityUsage)
	if err != nil {
		return runnerio.UsageCollection{}, err
	}
	return cordon.ReadAntigravityUsage(answer, request, c.homes.now())
}

func (c antigravityCaller) discoverModels(
	ctx context.Context, enrollment domain.ClientEnrollmentID, identity domain.AuthIdentityID,
) (runnerio.ModelReport, error) {
	var generation domain.EnrollmentGeneration
	if err := c.homes.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		generation, err = tx.AntigravityCallSignIn(ctx, enrollment, domain.AntigravityCallModelList)
		return err
	}); err != nil {
		return runnerio.ModelReport{}, err
	}
	answer, err := c.call(ctx, antigravitySignIn{
		enrollment: enrollment, identity: identity, host: generation.ExecutionHostID, generation: generation.Ordinal,
	}, domain.AntigravityCallModelList, cordon.AntigravityModels)
	if err != nil {
		return runnerio.ModelReport{}, err
	}
	return cordon.ReadAntigravityModels(answer)
}
