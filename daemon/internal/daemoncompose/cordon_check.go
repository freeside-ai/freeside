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

// Check is the engine's cordoned self-check port over the gate's launcher
// (#3627). Tier A: it decides what tree a check runs on and whether it runs
// under the class's proof. What it re-checks on every call:
//
//   - the gate isn't detaching, and once Detach begins no cancellation
//     reaches the check, as for a writer's Launch;
//   - under unattended operation now, or for an admission granted
//     unattended, the host's pre-job probe passes and the backend runs its
//     own probe first (RequireProof), so the check runs only under the
//     cordoned class's standing proof;
//   - the worktree is a copy of check.Workspace that follows no symlink:
//     a link is copied as a link, and anything but a directory, a regular
//     file, or a link refuses the copy.
//
// The check carries no token and its run never exports.
func (g *cordonGate) Check(ctx context.Context, check engine.CordonedCheck) (engine.CordonedCheckEnd, error) {
	if g.detaching.Load() {
		return engine.CordonedCheckEnd{}, stage.ErrCordonDetached
	}
	requireProof := g.unattended || check.OperatingMode == domain.ModeUnattended
	if requireProof {
		if err := g.probe(ctx, domain.BackendCordonedHostProcess); err != nil {
			return engine.CordonedCheckEnd{}, fmt.Errorf("prove the host before check %s: %w", check.RunID, err)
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
	res, err := g.backend.Check(checkCtx, cordon.CheckRequest{
		RunID: check.RunID, Repository: check.Repository, BaseRef: check.BaseRef, BaseSHA: check.BaseSHA,
		Argv: check.Argv, MaxOutputBytes: maxCheckOutputBytes, RequireProof: requireProof,
		Seeder: workspaceSeeder{workspace: check.Workspace},
	})
	if err != nil {
		if requireProof {
			if settleErr := g.settle(ctx, domain.BackendCordonedHostProcess, err); settleErr != nil {
				g.logger.Warn("settle the host's proof condition after a failed check", "error", settleErr)
			}
		}
		return engine.CordonedCheckEnd{}, cordonPortError(err)
	}
	return checkEnd(res)
}

// RecoverCheck is RecoverCheck of the engine's port: it refuses while the
// gate detaches, as Recover does.
func (g *cordonGate) RecoverCheck(ctx context.Context, runID string) (engine.CordonedCheckEnd, error) {
	if g.detaching.Load() {
		return engine.CordonedCheckEnd{}, stage.ErrCordonDetached
	}
	res, err := g.backend.RecoverCheck(ctx, cordon.CheckRecoverRequest{RunID: runID, MaxOutputBytes: maxCheckOutputBytes})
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

func (s workspaceSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	return copyWorkspace(s.workspace, dir)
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
