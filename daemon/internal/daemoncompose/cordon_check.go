package daemoncompose

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
)

// maxCheckOutputBytes bounds the output a check's end carries: the most one
// host launcher's reply carries, so a check reads the same wherever it ran.
const maxCheckOutputBytes = cordonhost.MaxCheckOutputBytes

var _ engine.CordonedCheckPort = (*cordonGate)(nil)

// Check is the engine's check port over the gate's launcher (#3627, #3628).
// Tier A: it decides what tree a check runs on and whether it runs under the
// class's proof. What it re-checks on every call:
//
//   - the gate's host launches the check's class (launchable), so an
//     uncordoned check never runs on the daemon's host;
//   - the gate isn't detaching, and once Detach begins no cancellation
//     reaches the check, as for a writer's Launch;
//   - the host isn't declared lost (refuseLost), before its probe, after it,
//     and once a desktop-control check holds the desktop, and a declaration
//     during any wait ends it with no check's end;
//   - under unattended operation now, or for an admission granted
//     unattended, the host's pre-job probe passes and the backend runs its
//     own probe first (RequireProof), so the check runs only under its
//     class's standing proof;
//   - a desktop-control check waits out a pass that uses the host's desktop,
//     and keeps passes off it until the check has returned;
//   - the worktree is a copy of check.Workspace that follows no symlink:
//     a link is copied as a link, and anything but a directory, a regular
//     file, or a link refuses the copy.
//
// The check carries no token and its run never exports.
func (g *cordonGate) Check(ctx context.Context, check engine.CordonedCheck) (engine.CordonedCheckEnd, error) {
	if g.detaching.Load() {
		return engine.CordonedCheckEnd{}, stage.ErrCordonDetached
	}
	if !launchable(check.Class, g.host) {
		return engine.CordonedCheckEnd{}, fmt.Errorf(
			"check %s is of class %q, which this host's cordon doesn't launch", check.RunID, check.Class)
	}
	if err := g.refuseLost(ctx); err != nil {
		return engine.CordonedCheckEnd{}, err
	}
	requireProof := g.unattended || check.OperatingMode == domain.ModeUnattended
	if requireProof {
		if _, err := untilHostLost(ctx, g, func() (struct{}, error) {
			return struct{}{}, g.probe(ctx, check.Class)
		}); err != nil {
			return engine.CordonedCheckEnd{}, fmt.Errorf("prove the host before check %s: %w", check.RunID, err)
		}
		// The probe may outlast a declaration that untilHostLost hasn't seen.
		if err := g.refuseLost(ctx); err != nil {
			return engine.CordonedCheckEnd{}, err
		}
	}
	checkCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		if !g.detaching.Load() {
			cancel()
		}
	})
	defer stop()
	// The wait for the desktop ends with ctx, and when the wait for the check
	// is given up. Nothing has started by then.
	waitCtx, giveUp := context.WithCancel(ctx)
	defer giveUp()
	res, err := untilHostLost(ctx, g, func() (cordon.CheckResult, error) {
		if check.Class.NeedsDesktopControl() {
			// A check given up on keeps passes off the desktop until it
			// returns, since until then it may still reach the host.
			done, err := g.takeDesktop(waitCtx)
			if err != nil {
				return cordon.CheckResult{}, err
			}
			defer done()
		}
		ended := func(error) {}
		if check.Class.NeedsSimulator() {
			ended = g.watchDeviceHold(ctx, check.RunID)
		}
		res, err := g.backend.Check(checkCtx, cordon.CheckRequest{
			Class: check.Class, RunID: check.RunID, Repository: check.Repository, BaseRef: check.BaseRef, BaseSHA: check.BaseSHA,
			Argv: check.Argv, MaxOutputBytes: maxCheckOutputBytes, RequireProof: requireProof,
			Seeder: workspaceSeeder{workspace: check.Workspace},
		})
		ended(err)
		// Settled before the desktop is let go, as a launch's failure is.
		if err != nil && requireProof {
			if settleErr := g.settle(ctx, check.Class, err); settleErr != nil {
				g.logger.Warn("settle the host's proof condition after a failed check", "error", settleErr)
			}
		}
		return res, err
	})
	if err != nil {
		return engine.CordonedCheckEnd{}, cordonPortError(err)
	}
	return checkEnd(res)
}

// RecoverCheck is RecoverCheck of the engine's port: it refuses while the
// gate detaches and, on a host that may have run a Simulator check, shows what
// holds the run's end, as Recover does. A host declared lost is not asked, and
// the refusal is never ErrCordonNoRun or an end: unlike an attempt, a check on
// such a host keeps its place until the host has returned and answered.
func (g *cordonGate) RecoverCheck(ctx context.Context, runID string) (engine.CordonedCheckEnd, error) {
	if g.detaching.Load() {
		return engine.CordonedCheckEnd{}, stage.ErrCordonDetached
	}
	if err := g.refuseLost(ctx); err != nil {
		return engine.CordonedCheckEnd{}, err
	}
	res, err := untilHostLost(ctx, g, func() (cordon.CheckResult, error) {
		ended := func(error) {}
		if g.host != domain.DaemonHostID {
			ended = g.watchDeviceHold(ctx, runID)
		}
		res, err := g.backend.RecoverCheck(ctx, cordon.CheckRecoverRequest{RunID: runID, MaxOutputBytes: maxCheckOutputBytes})
		ended(err)
		return res, err
	})
	if err != nil {
		return engine.CordonedCheckEnd{}, cordonPortError(err)
	}
	return checkEnd(res)
}

// checkEnd maps a check's end to the engine's, refusing an end the cordon
// doesn't name.
func checkEnd(res cordon.CheckResult) (engine.CordonedCheckEnd, error) {
	end := engine.CordonedCheckEnd{ExitCode: res.ExitCode, Output: res.Output, Truncated: res.Truncated, Reason: res.Reason}
	switch res.EndedBy {
	case cordon.EndedByExited:
		end.EndedBy = stage.CordonEndedByExited
	case cordon.EndedByStalled:
		end.EndedBy = stage.CordonEndedByStalled
	case cordon.EndedByCanceled:
		end.EndedBy = stage.CordonEndedByCanceled
	case cordon.EndedByLost:
		end.EndedBy = stage.CordonEndedByLost
	}
	if end.EndedBy == "" {
		return engine.CordonedCheckEnd{}, fmt.Errorf("cordon reported a check end %q", res.EndedBy)
	}
	return end, nil
}

// workspaceSeeder seeds a check's worktree with a copy of the verifier's
// workspace, which holds the imported commit's tree: that commit isn't on
// the forge before publication, so the forge can't seed it. It ignores the
// base it is asked for; the workspace is the base.
type workspaceSeeder struct{ workspace string }

func (s workspaceSeeder) FetchBaseWorktree(ctx context.Context, _, _, _, dir string) error {
	if err := copyWorkspace(s.workspace, dir); err != nil {
		return err
	}
	// A check given up on during the copy may have lost its workspace under
	// it, so what was copied starts nothing.
	return ctx.Err()
}

// copyWorkspace copies src into dst, which must not exist, without following
// a symlink: each link is recreated with its target text and never read
// through, and every read and write goes through an os.Root, so neither
// side resolves a path outside its tree. A file that is neither a
// directory, a regular file, nor a link refuses the copy, since the
// verifier's workspace never holds one. Modes keep their permission bits.
// No candidate code has run in src when it is copied: the verifier
// materializes a fresh workspace for each command.
func copyWorkspace(src, dst string) error {
	from, err := os.OpenRoot(src)
	if err != nil {
		return fmt.Errorf("open the verification workspace: %w", err)
	}
	defer from.Close() //nolint:errcheck // read-only
	if err := os.Mkdir(dst, 0o700); err != nil {
		return fmt.Errorf("create the check's worktree: %w", err)
	}
	to, err := os.OpenRoot(dst)
	if err != nil {
		return fmt.Errorf("open the check's worktree: %w", err)
	}
	defer to.Close() //nolint:errcheck // every write's own error is returned
	return fs.WalkDir(from.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch mode := info.Mode(); {
		case mode.IsDir():
			return to.Mkdir(name, mode.Perm()|0o700)
		case mode.Type() == fs.ModeSymlink:
			target, err := from.Readlink(name)
			if err != nil {
				return err
			}
			return to.Symlink(target, name)
		case mode.IsRegular():
			return copyWorkspaceFile(from, to, name, mode.Perm())
		default:
			return fmt.Errorf("verification workspace entry %q is a %s, not a file, directory, or link", name, mode.Type())
		}
	})
}

func copyWorkspaceFile(from, to *os.Root, name string, perm fs.FileMode) (err error) {
	in, err := from.Open(name)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // read-only
	out, err := to.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm|0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := out.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	_, err = io.Copy(out, in)
	return err
}
