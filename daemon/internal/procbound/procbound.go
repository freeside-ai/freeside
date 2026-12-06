package procbound

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// DefaultWaitDelay bounds the wait for a command's I/O pipes after its
// process exits or its context is canceled. It matches the bound the
// verify room and its git runner already chose independently.
const DefaultWaitDelay = 10 * time.Second

// Bind configures cmd's process-group and wait bounds. It must be called
// before the command starts, and cmd must have been created with
// exec.CommandContext: Start rejects a Cancel function on a Cmd built
// without a context.
//
// A waitDelay of zero or less selects DefaultWaitDelay. os/exec reads a
// zero WaitDelay as "wait forever", which is the failure this package
// exists to prevent, so an unbounded wait is deliberately not selectable
// here.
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

// Reap kills whatever remains of the command's process group. Call it
// once the process is done, after Run or Wait has returned, never before:
// it is the counterpart to WaitDelay, which unblocks the parent without
// terminating the descendant that blocked it.
//
// Best effort by design; ESRCH just means nothing lingered. Wait frees the
// leader's pid, but a process group cannot be recycled while it still has
// members, which is exactly the case worth reaping.
//
// Reap does nothing unless Bind put the child in its own group: without
// Setpgid the child sits in the daemon's process group, and the negated
// pid would name a group the daemon never created.
func Reap(cmd *exec.Cmd) {
	if cmd.Process == nil || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// Run is Bind, cmd.Run, and Reap in the one order that is correct, for the
// callers that own the whole command. Callers that drive the process
// themselves, through StdoutPipe and Start/Wait, use Bind and Reap
// directly around their own sequence.
//
// The error is cmd.Run's, unchanged: exec.ErrWaitDelay reports that the
// process finished but its pipes outlived it, which callers classify like
// any other failed invocation.
func Run(cmd *exec.Cmd, waitDelay time.Duration) error {
	Bind(cmd, waitDelay)
	err := cmd.Run()
	Reap(cmd)
	return err
}

// ErrQuiescenceUnproven means cancellation or reaping did not establish that
// the command's owned process group is absent. It must never release task WIP.
var ErrQuiescenceUnproven = errors.New("owned process group absence is unproven")

// ConfirmExit observes the exact group created by Bind, after Run or Wait
// has returned. A command that never started has no group to join. This is
// separate from Run's exit error: a failed command can still be quiescent.
// It never signals another process and cannot recover a PID after a restart.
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
