package ward

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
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

func (c AntigravityUsageCollector) collect(ctx context.Context, request UsageCollectionRequest) (UsageCollection, error) {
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
	out, err := runHeldAntigravityGuest(ctx, antigravityHeldGuestCall{
		runtime: c.Runtime, image: c.Image, gate: c.Gate, authorize: c.Authorize, release: c.Release,
		now: c.Now, logger: c.Logger, config: c.config,
		home: home, identity: request.Enrollment.AuthIdentityID, kind: domain.AntigravityCallUsageReading,
		notApproved: ErrAntigravityUsageNotApproved, holder: "usage", window: antigravityUsageHoldWindow,
		purpose: "a usage reading", guest: antigravityUsageGuest,
	})
	if err != nil {
		return UsageCollection{}, err
	}
	return judgeAntigravityUsage(out.status, out.stdout.Bytes(), out.stderr.Bytes(), request, c.Now())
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
