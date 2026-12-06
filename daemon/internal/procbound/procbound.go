package procbound

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

const DefaultWaitDelay = 10 * time.Second

func Bind(cmd *exec.Cmd, waitDelay time.Duration) {
	if waitDelay <= 0 {
		waitDelay = DefaultWaitDelay
	}
	cmd.WaitDelay = waitDelay
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return KillGroup(cmd.Process.Pid)
	}
}

func Reap(cmd *exec.Cmd) {
	if cmd.Process == nil || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

func Run(cmd *exec.Cmd, waitDelay time.Duration) error {
	Bind(cmd, waitDelay)
	err := cmd.Run()
	Reap(cmd)
	return err
}

var ErrQuiescenceUnproven = errors.New("owned process group absence is unproven")

func ConfirmExit(cmd *exec.Cmd, timeout time.Duration) error {
	if cmd == nil {
		return ErrQuiescenceUnproven
	}
	if cmd.Process == nil {
		return nil
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid || cmd.ProcessState == nil {
		return ErrQuiescenceUnproven
	}
	if timeout <= 0 {
		timeout = DefaultWaitDelay
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return awaitGroupAbsence(ctx, func() error { return syscall.Kill(-cmd.Process.Pid, 0) })
}

func awaitGroupAbsence(ctx context.Context, probe func() error) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := probe()
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil {
			return errors.Join(ErrQuiescenceUnproven, err)
		}
		select {
		case <-ctx.Done():
			return errors.Join(ErrQuiescenceUnproven, ctx.Err())
		case <-ticker.C:
		}
	}
}
