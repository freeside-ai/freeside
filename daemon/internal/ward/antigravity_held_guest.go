package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var errAntigravityHomeSignedOut = fmt.Errorf(
	"%w; sign in again with `freesided auth re-enroll`", ErrAntigravitySignedOut)

type antigravityHeldGuestCall struct {
	runtime   AttachedRuntime
	image     string
	gate      CLIHeldHomeGate
	authorize RuntimeResourceAuthorizer
	release   RuntimeResourceReleaser
	now       func() time.Time
	logger    *slog.Logger
	config    Config

	home        ReviewHome
	identity    domain.AuthIdentityID
	kind        domain.AntigravityCallKind
	notApproved error
	holder      string
	window      time.Duration
	purpose     string
	guest       antigravityGuest
}

type antigravityHeldGuestOutput struct {
	status         int
	stdout, stderr *procbound.TailBuffer
}

func runHeldAntigravityGuest(
	ctx context.Context, call antigravityHeldGuestCall,
) (_ antigravityHeldGuestOutput, retErr error) {
	owner, err := newOwnershipLabel()
	if err != nil {
		return antigravityHeldGuestOutput{}, fmt.Errorf("mint the Antigravity read-hold holder for %s", call.purpose)
	}
	lease, err := takeCLIHeldHome(ctx, call.gate, call.now, call.home, call.identity, call.kind,
		domain.InvocationID(call.holder+"-"+owner.Value), call.window)
	if errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		return antigravityHeldGuestOutput{}, fmt.Errorf("%w: %w", call.notApproved, err)
	}
	if err != nil {
		return antigravityHeldGuestOutput{}, fmt.Errorf("take the Antigravity home for %s: %w", call.purpose, err)
	}
	defer func() { retErr = errors.Join(retErr, lease.release(context.WithoutCancel(ctx))) }()
	if err := refuseHomeMountedWritable(ctx, call.runtime, call.home.Volume); err != nil {
		return antigravityHeldGuestOutput{}, err
	}
	guestHome := AntigravityHome{
		Runtime: call.runtime, Image: call.image, Volume: call.home.Volume, config: call.config,
		authorize: call.authorize, release: call.release, logger: call.logger,
	}
	if err := CheckAntigravityRunSettings(ctx, guestHome); err != nil {
		return antigravityHeldGuestOutput{}, fmt.Errorf("check the Antigravity home's settings for %s: %w", call.purpose, err)
	}
	if err := lease.verifyStillAdmissible(ctx); err != nil {
		return antigravityHeldGuestOutput{}, err
	}
	runCtx, cancel, err := lease.reserveStartAdmission(ctx)
	if err != nil {
		return antigravityHeldGuestOutput{}, err
	}
	defer cancel()
	out := antigravityHeldGuestOutput{
		stdout: procbound.NewTailBuffer(antigravityOutputCap),
		stderr: procbound.NewTailBuffer(antigravityOutputCap),
	}
	out.status, err = runAntigravityGuest(runCtx, guestHome, call.guest, antigravityStreams{
		stdout: out.stdout, stderr: out.stderr,
	})
	if err != nil {
		return antigravityHeldGuestOutput{}, err
	}
	if err := lease.verifyStillAdmissible(ctx); err != nil {
		return antigravityHeldGuestOutput{}, fmt.Errorf("discard the Antigravity answer to %s: %w", call.purpose, err)
	}
	if out.signedOut() {
		return antigravityHeldGuestOutput{}, errors.Join(errAntigravityHomeSignedOut,
			call.gate.RecordCLIHeldHomeLapse(context.WithoutCancel(ctx), call.home, call.now()))
	}
	return out, nil
}

func (o antigravityHeldGuestOutput) signedOut() bool {
	phrase := []byte(antigravitySignedOutPhrase)
	return o.status == 1 && (bytes.Contains(o.stdout.Bytes(), phrase) || bytes.Contains(o.stderr.Bytes(), phrase))
}
