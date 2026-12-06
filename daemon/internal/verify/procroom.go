package verify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

const DefaultMaxRoomOutputBytes = 1 << 20

const DefaultRoomWaitDelay = 10 * time.Second

type ProcRoom struct {
	Home           string
	MaxOutputBytes int64
	WaitDelay      time.Duration
	Invocations    []Invocation
}

type Invocation struct {
	Argv []string
	Dir  string
	Env  []string
}

var _ EnvRoom = (*ProcRoom)(nil)

func (r *ProcRoom) Run(ctx context.Context, workdir string, argv []string) (StepResult, error) {
	return r.RunEnv(ctx, workdir, argv, nil)
}

func (r *ProcRoom) RunEnv(ctx context.Context, workdir string, argv, extra []string) (StepResult, error) {
	if err := CheckRoomEnv(extra, "PATH", "HOME", "LC_ALL"); err != nil {
		return StepResult{}, err
	}
	if r.Home == "" {
		return StepResult{}, fmt.Errorf("proc room home is unset: %w", ErrInvalidOptions)
	}
	if len(argv) == 0 {
		return StepResult{}, fmt.Errorf("empty command: %w", ErrInvalidOptions)
	}
	maxBytes := r.MaxOutputBytes
	if maxBytes == 0 {
		maxBytes = DefaultMaxRoomOutputBytes
	}
	if maxBytes < 0 {
		return StepResult{}, fmt.Errorf("negative room output cap: %w", ErrInvalidOptions)
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + r.Home,
		"LC_ALL=C",
	}
	env = append(env, extra...)
	waitDelay := r.WaitDelay
	if waitDelay == 0 {
		waitDelay = DefaultRoomWaitDelay
	}
	if waitDelay < 0 {
		return StepResult{}, fmt.Errorf("negative room wait delay: %w", ErrInvalidOptions)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: argv comes from the parsed trusted recipe, never candidate bytes
	cmd.Dir = workdir
	cmd.Env = env
	cmd.WaitDelay = waitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = cancelProcessGroup(cmd)
	out := procbound.NewTailBuffer(maxBytes)
	cmd.Stdout, cmd.Stderr = out, out
	r.Invocations = append(r.Invocations, Invocation{Argv: argv, Dir: workdir, Env: env})
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	res := StepResult{Output: out.Bytes(), Truncated: out.Truncated()}
	if err == nil {
		return res, nil
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		res.ExitCode = -1
		return res, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		res.ExitCode = exit.ExitCode()
		return res, nil
	}
	return StepResult{}, fmt.Errorf("room could not execute %q: %w", argv[0], err)
}

func cancelProcessGroup(cmd *exec.Cmd) func() error {
	return func() error {
		if cmd.Process == nil {
			return nil
		}
		return procbound.KillGroup(cmd.Process.Pid)
	}
}
