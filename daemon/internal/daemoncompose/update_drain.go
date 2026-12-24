package daemoncompose

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ProvisionalUpdateError struct {
	Err error
}

func (e *ProvisionalUpdateError) Error() string { return e.Err.Error() }

func (e *ProvisionalUpdateError) Unwrap() error { return e.Err }

func BlocksDriverlessFallback(err error) bool {
	var provisional *ProvisionalUpdateError
	return errors.As(err, &provisional)
}

func ExecutableBuild() (domain.Digest, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the daemon executable: %w", err)
	}
	file, err := os.Open(path) //nolint:gosec // G304: the running executable's own path, from os.Executable
	if err != nil {
		return "", fmt.Errorf("open the daemon executable: %w", err)
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", fmt.Errorf("read the daemon executable: %w", err)
	}
	return domain.Digest(contentaddr.Format(sum.Sum(nil))), nil
}

func liftUpdateDrainAtStart(ctx context.Context, drain engine.UpdateDrain, logger *slog.Logger) error {
	lifted, err := drain.LiftForBuild(ctx)
	if err != nil {
		return fmt.Errorf("lift the update drain: %w", err)
	}
	if lifted {
		logger.Info("lifted the update drain a previous build requested", "build", drain.Build)
		return nil
	}
	var inForce *domain.UpdateDrainTransition
	if err := drain.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		inForce, err = tx.UpdateDrainInForce(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("read the update drain: %w", err)
	}
	if inForce != nil {
		logger.Warn("an update drain this build requested is still in force; nothing launches until freesided drain -cancel",
			"since", inForce.OccurredAt)
	}
	return nil
}

func liftExpectedUpdateDrainAtStart(
	ctx context.Context, drain engine.UpdateDrain, expected store.UpdateDrainLogEntry, logger *slog.Logger,
) error {
	var inForce *domain.UpdateDrainTransition
	if err := drain.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		inForce, err = tx.UpdateDrainInForce(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("read the update drain before lift: %w", err)
	}
	if inForce == nil ||
		inForce.State != expected.Transition.State ||
		inForce.Build != expected.Transition.Build ||
		inForce.Forced != expected.Transition.Forced ||
		!inForce.OccurredAt.Equal(expected.Transition.OccurredAt) {
		return errors.New("the update drain in force no longer matches the checkpointed drain")
	}
	lifted, err := drain.LiftForBuild(ctx)
	if err != nil {
		return fmt.Errorf("lift the update drain: %w", err)
	}
	if !lifted {
		return fmt.Errorf("update drain for build %s was not lifted by build %s", expected.Transition.Build, drain.Build)
	}
	logger.Info("lifted the update drain a previous build requested", "build", drain.Build)
	return nil
}

func ProbeUnlessDraining(
	ctx context.Context, st *store.Store, running *engine.RunningWork, probe CredentialIntegrityProbe,
	logger *slog.Logger,
) (CredentialIntegrityProbe, func(), error) {
	if probe == nil {
		return nil, func() {}, nil
	}
	probeCtx, end, err := running.BeginInterruptibleUnlessDraining(
		ctx, st, domain.RestartBlockerProbe, engine.OperationWork("credential-integrity-probe"))
	if store.NewWorkClosed(err) || errors.Is(err, engine.ErrWorkInterrupted) {
		if logger != nil {
			logger.Info("credential-integrity probe skipped while an update drain or an execution pause is in force")
		}
		return nil, func() {}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	wrapped := CredentialIntegrityProbe(func(callCtx context.Context) ([]operations.CredentialIntegrityOutcome, error) {
		runCtx, stop := context.WithCancelCause(probeCtx)
		stopParent := context.AfterFunc(callCtx, func() { stop(context.Cause(callCtx)) })
		defer stopParent()
		defer stop(nil)
		outcomes, err := probe(runCtx)
		if errors.Is(context.Cause(probeCtx), engine.ErrWorkInterrupted) {
			if logger != nil {
				logger.Info("credential-integrity probe interrupted by update drain; skipped")
			}
			return nil, engine.ErrWorkInterrupted
		}
		return outcomes, err
	})
	return wrapped, end, nil
}
