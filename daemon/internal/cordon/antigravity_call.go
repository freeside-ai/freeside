package cordon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type AntigravityOperation string

const (
	AntigravityModels AntigravityOperation = "models"
	AntigravityUsage  AntigravityOperation = "usage"
)

var AllAntigravityOperations = []AntigravityOperation{AntigravityModels, AntigravityUsage}

func (o AntigravityOperation) Valid() bool { return o.args() != nil }

func (o AntigravityOperation) args() []string {
	switch o {
	case AntigravityModels:
		return []string{"models"}
	case AntigravityUsage:
		return []string{"usage", "--json"}
	}
	return nil
}

const (
	antigravityCallPrefix  = "agy-call-"
	antigravityCallTimeout = 2 * time.Minute
	MaxAntigravityAnswer   = 64 << 10

	antigravityCallsLock = "antigravity-calls.lock"
	antigravityLockRetry = 100 * time.Millisecond
)

type AntigravityCallRequest struct {
	Home         AntigravityHome
	Operation    AntigravityOperation
	RequireProof bool
}

type AntigravityAnswer struct {
	ExitCode  int
	Stdout    []byte
	Truncated bool
	SignedOut bool
}

func (b *Backend) AntigravityCall(ctx context.Context, req AntigravityCallRequest) (AntigravityAnswer, error) {
	if err := req.validate(); err != nil {
		return AntigravityAnswer{}, err
	}
	unlock, err := lockAntigravityCalls(ctx, b.stateDir())
	if err != nil {
		return AntigravityAnswer{}, err
	}
	defer unlock()
	if err := b.releaseLeftCalls(ctx); err != nil {
		return AntigravityAnswer{}, err
	}
	return b.antigravityCall(ctx, req)
}

func (b *Backend) antigravityCall(ctx context.Context, req AntigravityCallRequest) (_ AntigravityAnswer, err error) {
	if err := b.askBeforeAntigravity(ctx, domain.BackendCordonedHostProcess, req.RequireProof); err != nil {
		return AntigravityAnswer{}, err
	}
	paths := b.antigravityPaths(req.Home)
	runID := antigravityCallPrefix + newNonce()
	l, err := b.claimLaunchUnder(runID, func(l layout) []byte { return paths.rules(b.rules, l) })
	if err != nil {
		return AntigravityAnswer{}, err
	}
	defer func() { err = dropEndedLaunch(l, err) }()
	if err := stageAntigravityHome(paths.home, l.agyHome); err != nil {
		return AntigravityAnswer{}, err
	}
	if err := b.antigravityStartRefusal(ctx); err != nil {
		return AntigravityAnswer{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, antigravityCallTimeout)
	defer cancel()
	res, err := b.supervise(callCtx, l, supervisorRequest{
		RunID: runID, Kind: kindAntigravityCall,
		Program: supervisedProcess{
			Argv: b.programArgv(l, paths.program, req.Operation.args()...), Dir: l.tmp, Env: antigravityEnv(b.cfg, l),
		},
	}, nil)
	if err != nil {
		return AntigravityAnswer{}, err
	}
	if res.EndedBy != EndedByExited {
		return AntigravityAnswer{}, fmt.Errorf("cordon: the Antigravity %s call ended %s", req.Operation, res.EndedBy)
	}
	answer := AntigravityAnswer{ExitCode: res.ExitCode}
	if answer.Stdout, answer.Truncated, err = readTail(l.transcript, MaxAntigravityAnswer); err != nil {
		return AntigravityAnswer{}, err
	}
	answer.SignedOut, err = AntigravitySignedOut(res)
	return answer, err
}

func (r AntigravityCallRequest) validate() error {
	if !r.Operation.Valid() {
		return fmt.Errorf("cordon: unknown Antigravity operation %q", r.Operation)
	}
	if r.Home == (AntigravityHome{}) {
		return errors.New("cordon: an Antigravity call needs its sign-in's home")
	}
	return nil
}

func lockAntigravityCalls(ctx context.Context, stateDir string) (unlock func(), _ error) {
	f, err := os.OpenFile(filepath.Join(stateDir, antigravityCallsLock), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: a fixed name in the daemon's state directory
	if err != nil {
		return nil, fmt.Errorf("cordon: open the Antigravity call lock: %w", err)
	}
	retry := time.NewTicker(antigravityLockRetry)
	defer retry.Stop()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(fmt.Errorf("cordon: take the Antigravity call lock: %w", err), f.Close())
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(fmt.Errorf("cordon: another Antigravity call is running: %w", ctx.Err()), f.Close())
		case <-retry.C:
		}
	}
}

func (b *Backend) releaseLeftCalls(ctx context.Context) error {
	ids, err := runIDsIn(b.cfg.RunsRoot)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !strings.HasPrefix(id, antigravityCallPrefix) {
			continue
		}
		l, err := b.existingRun(ctx, id)
		if err != nil {
			return err
		}
		if _, _, err := b.awaitEnd(ctx, l, id); err != nil {
			return fmt.Errorf("cordon: an earlier Antigravity call hasn't ended: %w", err)
		}
		if err := os.RemoveAll(l.dir); err != nil {
			return fmt.Errorf("cordon: release %s: %w", id, err)
		}
	}
	return nil
}
