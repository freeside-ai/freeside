package ward

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var ErrAntigravityUsageNotApproved = fmt.Errorf(
	"no standing approval on this Antigravity sign-in names a usage reading (%s); approve one to read its usage",
	domain.AntigravityCallUsageReading)

type AntigravityUsageCollector struct {
	Runtime    AttachedRuntime
	Image      string
	Gate       CLIHeldHomeGate
	Authorize  RuntimeResourceAuthorizer
	Release    RuntimeResourceReleaser
	HomeVolume func(ctx context.Context, enrollment domain.ClientEnrollmentID, generation int) (string, error)
	Now        func() time.Time
	Logger     *slog.Logger
	config     Config
}

var _ UsageCollector = AntigravityUsageCollector{}

func (c AntigravityUsageCollector) CollectUsage(
	ctx context.Context, request UsageCollectionRequest,
) (UsageCollection, error) {
	collection, err := c.collect(ctx, request)
	if err != nil && c.Logger != nil {
		c.Logger.Warn("Antigravity usage collection failed", "enrollment", request.Enrollment.ID, "error", err)
	}
	return collection, err
}

func (c AntigravityUsageCollector) collect(
	ctx context.Context, request UsageCollectionRequest,
) (_ UsageCollection, retErr error) {
	if err := c.validate(request); err != nil {
		return UsageCollection{}, err
	}
	volume, err := c.HomeVolume(ctx, request.Enrollment.ID, request.Generation)
	if err != nil {
		return UsageCollection{}, fmt.Errorf("find the Antigravity home for a usage reading: %w", err)
	}
	home := ReviewHome{EnrollmentID: request.Enrollment.ID, Generation: request.Generation, Volume: volume}
	if err := home.validate(); err != nil {
		return UsageCollection{}, err
	}
	owner, err := newOwnershipLabel()
	if err != nil {
		return UsageCollection{}, errors.New("mint Antigravity usage read-hold holder")
	}
	now := c.Now()
	hold, err := c.Gate.AcquireCLIHeldHomeRead(
		ctx, home, request.Enrollment.AuthIdentityID, domain.AntigravityCallUsageReading,
		domain.InvocationID("usage-"+owner.Value), now, now.Add(antigravityUsageHoldWindow),
	)
	if errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		return UsageCollection{}, fmt.Errorf("%w: %w", ErrAntigravityUsageNotApproved, err)
	}
	if err != nil {
		return UsageCollection{}, fmt.Errorf("take the Antigravity home for a usage reading: %w", err)
	}
	lease := &cliHeldHomeLease{
		gate: c.Gate, now: c.Now, home: home, kind: domain.AntigravityCallUsageReading, hold: hold,
	}
	defer func() { retErr = errors.Join(retErr, lease.release(context.WithoutCancel(ctx))) }()
	if err := refuseHomeMountedWritable(ctx, c.Runtime, home.Volume); err != nil {
		return UsageCollection{}, err
	}
	guestHome := AntigravityHome{
		Runtime: c.Runtime, Image: c.Image, Volume: home.Volume, config: c.config,
		authorize: c.Authorize, release: c.Release, logger: c.Logger,
	}
	if err := CheckAntigravityRunSettings(ctx, guestHome); err != nil {
		return UsageCollection{}, fmt.Errorf("check the Antigravity home's settings for a usage reading: %w", err)
	}
	if err := lease.verifyStillAdmissible(ctx); err != nil {
		return UsageCollection{}, err
	}
	runCtx, cancel, err := lease.reserveStartAdmission(ctx)
	if err != nil {
		return UsageCollection{}, err
	}
	defer cancel()
	stdout := procbound.NewTailBuffer(antigravityOutputCap)
	stderr := procbound.NewTailBuffer(antigravityOutputCap)
	status, err := runAntigravityGuest(runCtx, guestHome, antigravityUsageGuest, antigravityStreams{
		stdout: stdout, stderr: stderr,
	})
	if err != nil {
		return UsageCollection{}, err
	}
	if err := lease.verifyStillAdmissible(ctx); err != nil {
		return UsageCollection{}, fmt.Errorf("discard the Antigravity usage reading: %w", err)
	}
	return judgeAntigravityUsage(status, stdout.Bytes(), stderr.Bytes(), request, c.Now())
}

func (c AntigravityUsageCollector) validate(request UsageCollectionRequest) error {
	switch {
	case c.Runtime == nil || c.Gate == nil || c.HomeVolume == nil || c.Now == nil:
		return fmt.Errorf("%w: the Antigravity usage collector needs its runtime, home gate, volume lookup, and clock",
			ErrInvalidConfig)
	case !digestPinnedImagePattern.MatchString(c.Image) || !cliSafe(c.Image):
		return fmt.Errorf("%w: the agy image must be a digest-pinned reference", ErrInvalidConfig)
	case request.Enrollment.HarnessClient != domain.HarnessClientAntigravityCLI:
		return fmt.Errorf("%w: enrollment %s is not an Antigravity enrollment", ErrInvalidConfig, request.Enrollment.ID)
	case request.Enrollment.AuthIdentityID == "":
		return fmt.Errorf("%w: enrollment %s names no identity", ErrInvalidConfig, request.Enrollment.ID)
	}
	return nil
}
