package cordon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

type processSpec struct {
	argv           []string
	dir            string
	env            []string
	stdin          io.Reader
	secret         *os.File
	stdout, stderr io.Writer
	mergeStderr    bool
}

type process interface {
	pid() int
	wait() (int, error)
	signalGroup(sig syscall.Signal) error
	closeIO(d time.Duration)
}

type execProcess struct {
	cmd        *exec.Cmd
	cancel     context.CancelFunc
	stdinW     *os.File
	outputs    []*os.File
	outputDone chan struct{}
}

func startExec(spec processSpec) (process, error) {
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, spec.argv[0], spec.argv[1:]...) //nolint:gosec // G204: sandbox-exec with the backend's own rule file and the configured program
	cmd.Dir = spec.dir
	cmd.Env = spec.env
	procbound.Bind(cmd, 0)
	p := &execProcess{cmd: cmd, cancel: cancel, outputDone: make(chan struct{})}
	var childEnds []*os.File
	fail := func(err error) (process, error) {
		for _, f := range append(append(childEnds, p.stdinW), p.outputs...) {
			if f != nil {
				_ = f.Close()
			}
		}
		cancel()
		return nil, err
	}
	if spec.stdin != nil {
		r, w, err := os.Pipe()
		if err != nil {
			return fail(fmt.Errorf("stdin pipe: %w", err))
		}
		cmd.Stdin, p.stdinW = r, w
		childEnds = append(childEnds, r)
	}
	if spec.secret != nil {
		cmd.ExtraFiles = []*os.File{spec.secret}
	}
	var sinks []io.Writer
	for _, stream := range []struct {
		name string
		sink io.Writer
		set  func(io.Writer)
	}{
		{"stdout", spec.stdout, func(w io.Writer) { cmd.Stdout = w }},
		{"stderr", spec.stderr, func(w io.Writer) { cmd.Stderr = w }},
	} {
		if stream.sink == nil || (stream.name == "stderr" && spec.mergeStderr) {
			continue
		}
		r, w, err := os.Pipe()
		if err != nil {
			return fail(fmt.Errorf("%s pipe: %w", stream.name, err))
		}
		stream.set(w)
		childEnds = append(childEnds, w)
		p.outputs, sinks = append(p.outputs, r), append(sinks, stream.sink)
	}
	if spec.mergeStderr {
		cmd.Stderr = cmd.Stdout
	}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	for _, f := range childEnds {
		_ = f.Close()
	}
	if spec.stdin != nil {
		go func() {
			_, _ = io.Copy(p.stdinW, spec.stdin)
			_ = p.stdinW.Close()
		}()
	}
	var copies sync.WaitGroup
	for i, r := range p.outputs {
		copies.Go(func() { _, _ = io.Copy(sinks[i], r) })
	}
	go func() {
		copies.Wait()
		close(p.outputDone)
	}()
	return p, nil
}

func secretPipe(secret []byte) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("secret pipe: %w", err)
	}
	_, err = w.Write(secret)
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = r.Close()
		return nil, fmt.Errorf("write secret pipe: %w", err)
	}
	return r, nil
}

func (p *execProcess) pid() int { return p.cmd.Process.Pid }

func (p *execProcess) wait() (int, error) {
	err := p.cmd.Wait()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return -1, err
	}
	return p.cmd.ProcessState.ExitCode(), nil
}

func (p *execProcess) signalGroup(sig syscall.Signal) error {
	if err := syscall.Kill(-p.cmd.Process.Pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func (p *execProcess) closeIO(d time.Duration) {
	if len(p.outputs) > 0 {
		select {
		case <-p.outputDone:
		case <-time.After(d):
		}
		for _, r := range p.outputs {
			_ = r.Close()
		}
	}
	<-p.outputDone
	if p.stdinW != nil {
		_ = p.stdinW.Close()
	}
	p.cancel()
}
