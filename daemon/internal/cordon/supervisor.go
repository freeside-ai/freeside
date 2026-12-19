package cordon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

var superviseVerb = []string{"cordon", "supervise"}

const (
	supervisorDone     = 0
	supervisorFailed   = 1
	supervisorUsage    = 2
	supervisorUnproven = 3
	supervisorBlocked  = 16
)

func RunSupervisor(args []string) int {
	secret := inheritedSecret()
	if len(args) != 2 || !filepath.IsAbs(args[0]) || !plainRunID(args[1]) {
		if secret != nil {
			_ = secret.Close()
		}
		fmt.Fprintln(os.Stderr, "usage: freesided cordon supervise <runs-root> <run-id>")
		return supervisorUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	s := superviseEnv{l: layoutFor(args[0], args[1]), runID: args[1], start: startExec, secret: secret, simulator: newSimulatorHost, listen: listenLoopback}
	host, err := newHostProcesses()
	if err == nil {
		s.host = host
		var found bool
		s.self, found, err = host.lookup(os.Getpid())
		if err == nil && !found {
			err = errors.New("the supervisor can't find itself")
		}
	}
	if err != nil {
		if secret != nil {
			_ = secret.Close()
		}
		fmt.Fprintf(os.Stderr, "cordon supervise %s: %v\n", args[1], err)
		return supervisorUnproven
	}
	return s.supervise(ctx, os.Stderr)
}

func inheritedSecret() *os.File {
	var st unix.Stat_t
	if err := unix.Fstat(tokenFD, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO {
		return nil
	}
	syscall.CloseOnExec(tokenFD)
	return os.NewFile(tokenFD, "token")
}

type superviseEnv struct {
	l      layout
	runID  string
	host   hostProcesses
	start  func(processSpec) (process, error)
	self   hostProcess
	secret *os.File

	simulator func(env []string) simulatorHost
	listen    func() (net.Listener, error)
}

func (s superviseEnv) supervise(ctx context.Context, stderr io.Writer) int {
	defer func() {
		if s.secret != nil {
			_ = s.secret.Close()
		}
	}()
	status, err := s.run(ctx, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cordon supervise %s: %v\n", s.runID, err)
	}
	return status
}

func (s *superviseEnv) run(ctx context.Context, said io.Writer) (int, error) {
	var req supervisorRequest
	if err := readRecord(s.l.request, &req); err != nil {
		return supervisorFailed, err
	}
	if err := req.check(s.runID); err != nil {
		return supervisorFailed, err
	}
	var takesInput, oneStream, promptOnStdin, promptAsArgument, relayed bool
	switch req.Kind {
	case kindWriter, kindReview:
		takesInput = true
	case kindCheck:
		oneStream = true
	case kindProbe, kindAntigravityCall:
	case kindCodexReview, kindCodexWriter:
		promptOnStdin = true
	case kindAntigravityReview:
		promptAsArgument = true
	case kindAntigravitySession:
		relayed = true
	}
	switch {
	case takesInput && s.secret == nil:
		return supervisorFailed, fmt.Errorf("cordon: a %s launch needs the token's pipe, and the supervisor holds none", req.Kind)
	case !takesInput && s.secret != nil:
		return supervisorFailed, fmt.Errorf("cordon: a %s launch takes no token, but the supervisor holds a pipe on descriptor %d", req.Kind, tokenFD)
	}
	won, err := claimRun(s.l, s.runID, &claimedProcess{PID: s.self.pid, Start: s.self.start})
	if err != nil {
		return supervisorFailed, err
	}
	if !won {
		return supervisorDone, nil
	}
	lim := limits{stall: time.Duration(req.StallLimit), endGrace: time.Duration(req.EndGrace), endProof: time.Duration(req.EndProofTimeout)}
	end := endRecord{RunID: s.runID, Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA}
	transcript, err := os.OpenFile(s.l.transcript, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return supervisorFailed, fmt.Errorf("cordon: create transcript: %w", err)
	}
	defer func() { _ = transcript.Close() }()
	stderr, err := os.OpenFile(s.l.stderr, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return supervisorFailed, fmt.Errorf("cordon: create stderr: %w", err)
	}
	defer func() { _ = stderr.Close() }()
	target := proofTarget{tag: s.l.tag, control: s.l.control}
	c, err := startCanary(s.start, s.host, &target, processSpec{argv: req.Canary.Argv, dir: req.Canary.Dir, env: req.Canary.Env}, lim.endProof)
	if err != nil {
		return failedStatus(err), err
	}
	defer c.close()
	canceled, err := cancellationRequested(s.l, s.runID)
	if err != nil {
		return s.failWithoutProgram(ctx, target, lim, err)
	}
	if canceled || ctx.Err() != nil {
		end.EndedBy, end.ExitCode = EndedByCanceled, -1
		if err := s.endWithoutProgram(ctx, target, lim, EndedByCanceled, &end); err != nil {
			return failedStatus(err), err
		}
		return supervisorDone, nil
	}
	var devices *deviceEnd
	if req.Simulator != nil {
		base, err := s.recordBaseline(ctx, *req.Simulator)
		if err != nil {
			return s.failWithoutProgram(ctx, target, lim, err)
		}
		devices = &deviceEnd{
			sim: s.simulator(req.Simulator.Env), l: s.l, runID: s.runID, base: base, tracked: map[string][]claimedProcess{},
			said: func(err error) { _, _ = fmt.Fprintf(said, "cordon supervise %s: the end is held: %v\n", s.runID, err) },
		}
	}
	spec := processSpec{argv: req.Program.Argv, dir: req.Program.Dir, env: req.Program.Env, secret: s.secret}
	var input *inputFeed
	var feed *acpFeed
	if takesInput || promptOnStdin || promptAsArgument || relayed {
		prompt, err := os.ReadFile(s.l.prompt)
		if err == nil && !utf8.Valid(prompt) {
			err = errors.New("it is not UTF-8")
		}
		if err != nil {
			return s.failWithoutProgram(ctx, target, lim, fmt.Errorf("cordon: read the prompt: %w", err))
		}
		switch {
		case takesInput:
			input = newInputFeed(s.l, s.runID, prompt, req.AskUsage)
			spec.stdin = input.reader
		case promptOnStdin:
			spec.stdin = bytes.NewReader(prompt)
		case promptAsArgument:
			spec.argv = append(slices.Clone(spec.argv), antigravityPromptFlag, string(prompt))
		case relayed:
			if feed, err = newACPFeed(s.l, s.runID, prompt, req.Model, req.Program.Dir, transcript, lim.endGrace); err != nil {
				return s.failWithoutProgram(ctx, target, lim, err)
			}
			defer func() { _, _ = feed.stop() }()
			spec.stdin = feed.stdin()
		}
	}
	if req.CodexRelay != nil {
		relay, err := startCodexRelay(s.l, req.CodexRelay.Upstream, s.listen)
		if err == nil {
			defer relay.close()
			spec.argv, err = relay.argv(spec.argv)
			spec.env = relay.env(spec.env)
		}
		if err != nil {
			return s.failWithoutProgram(ctx, target, lim, err)
		}
	}
	activity := newActivity()
	spec.stdout, spec.stderr, spec.mergeStderr = activity.to(transcript), activity.to(stderr), oneStream
	if input != nil {
		spec.stdout = input.stdout(spec.stdout)
	}
	if feed != nil {
		spec.stdout = activity.marking(feed.stdout())
	}
	agent, err := s.start(spec)
	if s.secret != nil {
		_ = s.secret.Close()
		s.secret = nil
	}
	if err != nil {
		return s.failWithoutProgram(ctx, target, lim, fmt.Errorf("cordon: start the agent: %w", err))
	}
	if input != nil {
		input.start()
	}
	watchCtx := ctx
	if feed != nil {
		var stopWatch context.CancelFunc
		watchCtx, stopWatch = context.WithCancel(context.WithoutCancel(ctx))
		defer stopWatch()
		feed.start(ctx, stopWatch)
	}
	endedBy, exitCode, waitErr := watch(watchCtx, lim, agent, activity)
	if feed != nil {
		feed.agentEnded()
	}
	dropErr := dropStagedCredential(s.l)
	if input != nil {
		if err := input.stop(); err != nil {
			_, _ = fmt.Fprintf(said, "cordon supervise %s: the agent's input: %v\n", s.runID, err)
		}
	}
	if err := endLaunch(context.WithoutCancel(ctx), s.host, target, lim.endProof); err != nil {
		return blockedStatus(endedBy), &BlockedError{RunID: s.runID, EndedBy: endedBy, Err: errors.Join(err, dropErr)}
	}
	agent.closeIO(lim.endGrace)
	if feed != nil {
		result, err := feed.stop()
		if err != nil {
			_, _ = fmt.Fprintf(said, "cordon supervise %s: the agent's input: %v\n", s.runID, err)
		}
		if err := writeACPResult(s.l, result); err != nil {
			return supervisorFailed, err
		}
	}
	if dropErr != nil {
		return supervisorFailed, dropErr
	}
	if waitErr != nil {
		return supervisorFailed, fmt.Errorf("cordon: wait for the agent: %w", waitErr)
	}
	if err := activity.err(); err != nil {
		return supervisorFailed, fmt.Errorf("cordon: write the agent's output: %w", err)
	}
	if err := errors.Join(transcript.Sync(), stderr.Sync()); err != nil {
		return supervisorFailed, fmt.Errorf("cordon: sync the agent's output: %w", err)
	}
	end.EndedBy, end.ExitCode = endedBy, exitCode
	if devices != nil {
		if err := writeHeld(s.l, end); err != nil {
			return supervisorFailed, err
		}
		if err := devices.await(context.WithoutCancel(ctx)); err != nil {
			return supervisorFailed, err
		}
	}
	if err := writeEndRecord(s.l, end); err != nil {
		return supervisorFailed, err
	}
	return supervisorDone, nil
}

func (s *superviseEnv) recordBaseline(ctx context.Context, req simulatorRequest) (simBaseline, error) {
	base, err := takeBaseline(ctx, s.simulator(req.Env), s.runID)
	if err != nil {
		return simBaseline{}, err
	}
	if err := makeSyncedDir(filepath.Dir(s.l.simulator)); err != nil {
		return simBaseline{}, err
	}
	if err := makeSyncedDir(s.l.simulator); err != nil {
		return simBaseline{}, err
	}
	return base, writeRecordUpTo(s.l.baseline, base, maxSimulatorRecordBytes)
}

func makeSyncedDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("cordon: create %s: %w", dir, err)
	}
	if err := atomicfile.SyncDir(filepath.Dir(dir)); err != nil {
		return fmt.Errorf("cordon: sync %s: %w", filepath.Dir(dir), err)
	}
	return nil
}

func (s *superviseEnv) endWithoutProgram(ctx context.Context, target proofTarget, lim limits, endedBy EndedBy, end *endRecord) error {
	dropErr := dropStagedCredential(s.l)
	if err := endLaunch(context.WithoutCancel(ctx), s.host, target, lim.endProof); err != nil {
		return &BlockedError{RunID: s.runID, EndedBy: endedBy, Err: errors.Join(err, dropErr)}
	}
	if end == nil || dropErr != nil {
		return dropErr
	}
	return writeEndRecord(s.l, *end)
}

func (s *superviseEnv) failWithoutProgram(ctx context.Context, target proofTarget, lim limits, err error) (int, error) {
	err = errors.Join(err, s.endWithoutProgram(ctx, target, lim, EndedByExited, nil))
	return failedStatus(err), err
}

func failedStatus(err error) int {
	var blocked *BlockedError
	switch {
	case errors.As(err, &blocked):
		return blockedStatus(blocked.EndedBy)
	case errors.Is(err, ErrRunEndUnproven):
		return supervisorUnproven
	default:
		return supervisorFailed
	}
}

func blockedStatus(endedBy EndedBy) int {
	for i, e := range AllEndedBy {
		if e == endedBy {
			return supervisorBlocked + i
		}
	}
	return supervisorBlocked + len(AllEndedBy)
}

type canary struct {
	p     process
	input io.Closer
}

func startCanary(start func(processSpec) (process, error), host hostProcesses, target *proofTarget, spec processSpec, timeout time.Duration) (*canary, error) {
	hold, input := io.Pipe()
	spec.stdin = hold
	p, err := start(spec)
	if err != nil {
		_ = input.Close()
		return nil, fmt.Errorf("cordon: start the canary: %w", err)
	}
	c := &canary{p: p, input: input}
	target.canary = p.pid()
	if err := awaitMember(context.Background(), host, *target, timeout); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *canary) close() {
	_ = c.p.signalGroup(syscall.SIGKILL)
	_ = c.input.Close()
	_, _ = c.p.wait()
	c.p.closeIO(0)
}

type supervisorSpec struct {
	argv           []string
	stderr, secret *os.File
}

type supervisorProcess interface {
	wait() int
}

type execSupervisor struct{ cmd *exec.Cmd }

func startSupervisorExec(spec supervisorSpec) (supervisorProcess, error) {
	defer func() {
		_ = spec.stderr.Close()
		if spec.secret != nil {
			_ = spec.secret.Close()
		}
	}()
	cmd := exec.Command(spec.argv[0], spec.argv[1:]...) //nolint:gosec // G204: the daemon's own executable; no context, since nothing may end it with the daemon
	cmd.Dir = "/"
	cmd.Env = []string{}
	cmd.Stderr = spec.stderr
	if spec.secret != nil {
		cmd.ExtraFiles = []*os.File{spec.secret}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return execSupervisor{cmd: cmd}, nil
}

func (s execSupervisor) wait() int {
	_ = s.cmd.Wait()
	return s.cmd.ProcessState.ExitCode()
}

func (b *Backend) supervise(ctx context.Context, l layout, req supervisorRequest, secret []byte) (LaunchResult, error) {
	req.Version = requestVersion
	req.Canary = supervisedProcess{Argv: confinedArgv(b.cfg, l, canaryProgram), Dir: l.runRoot, Env: launchEnv(b.cfg, l)}
	req.StallLimit, req.EndGrace, req.EndProofTimeout = int64(b.cfg.StallLimit), int64(b.cfg.EndGrace), int64(b.cfg.EndProofTimeout)
	if err := writeRecord(l.request, req); err != nil {
		return LaunchResult{}, err
	}
	stderr, err := os.OpenFile(l.supervisorStderr, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return LaunchResult{}, fmt.Errorf("cordon: create the supervisor's stderr: %w", err)
	}
	spec := supervisorSpec{argv: append([]string{b.daemonPath}, append(superviseVerb, b.cfg.RunsRoot, req.RunID)...), stderr: stderr}
	if secret != nil {
		if spec.secret, err = secretPipe(secret); err != nil {
			_ = stderr.Close()
			return LaunchResult{}, err
		}
	}
	sup, err := b.startSupervisor(spec)
	if err != nil {
		return LaunchResult{}, fmt.Errorf("cordon: start the supervisor: %w", err)
	}
	exited := make(chan int, 1)
	go func() { exited <- sup.wait() }()
	status, err := b.awaitSupervisor(ctx, req.RunID, exited, nil, true)
	if errors.Is(err, ErrDetached) {
		return LaunchResult{}, err
	}
	if err != nil {
		if _, endErr := readRecordedEnd(l, req.RunID); errors.Is(endErr, ErrNoEndRecord) {
			err = errors.Join(err, supervisorError(l, req.RunID, status))
		}
		return LaunchResult{}, err
	}
	read := readEndRecord
	if !req.Kind.writes() && req.Kind != kindAntigravitySession && !req.Kind.isReview() {
		read = readRecordedEnd
	}
	end, err := read(l, req.RunID)
	if errors.Is(err, ErrNoEndRecord) {
		return LaunchResult{}, supervisorError(l, req.RunID, status)
	}
	if err != nil {
		return LaunchResult{}, err
	}
	return LaunchResult{
		ExitCode: end.ExitCode, EndedBy: end.EndedBy, TranscriptPath: l.transcript, StderrPath: l.stderr,
		Configuration: req.Configuration,
	}, nil
}

const supervisorPollInterval = 100 * time.Millisecond

func (b *Backend) awaitSupervisor(ctx context.Context, runID string, exited <-chan int, gone func() (bool, error), cancelRun bool) (int, error) {
	var tick <-chan time.Time
	if gone != nil {
		t := time.NewTicker(supervisorPollInterval)
		defer t.Stop()
		tick = t.C
	}
	done := ctx.Done()
	var retryCancel <-chan time.Time
	var cancelErr error
	requestCancellation := func() {
		retryCancel, cancelErr = nil, b.RequestCancellation(context.WithoutCancel(ctx), runID)
		if cancelErr != nil {
			retryCancel = time.After(supervisorPollInterval)
		}
	}
	for {
		select {
		case status := <-exited:
			if cancelErr != nil {
				return status, fmt.Errorf("cordon: request the cancellation of %s: %w", runID, cancelErr)
			}
			return status, nil
		case <-done:
			if !cancelRun {
				return -1, ctx.Err()
			}
			done = nil
			requestCancellation()
		case <-retryCancel:
			requestCancellation()
		case <-b.detached:
			return -1, fmt.Errorf("%w: %s keeps running", ErrDetached, runID)
		case <-tick:
			isGone, err := gone()
			if err != nil || isGone {
				return -1, err
			}
		}
	}
}

func supervisorError(l layout, runID string, status int) error {
	said := lastLine(l.supervisorStderr)
	switch {
	case status == supervisorDone:
		return fmt.Errorf("cordon: launch %s was claimed by recovery before its supervisor started it", runID)
	case status == supervisorFailed:
		return fmt.Errorf("cordon: launch %s failed: %s", runID, said)
	case status == supervisorUnproven:
		return fmt.Errorf("%w: launch %s: %s", ErrRunEndUnproven, runID, said)
	case status >= supervisorBlocked && status < supervisorBlocked+len(AllEndedBy):
		return &BlockedError{RunID: runID, EndedBy: AllEndedBy[status-supervisorBlocked], Err: fmt.Errorf("%w: %s", ErrRunEndUnproven, said)}
	default:
		return &BlockedError{RunID: runID, Err: fmt.Errorf("%w: the supervisor ended with status %d before it recorded an end: %s",
			ErrRunEndUnproven, status, said)}
	}
}

const maxSaid = 4 << 10

func lastLine(path string) string {
	f, err := os.Open(path) //nolint:gosec // G304: the supervisor's stderr in the launch's own control directory
	if err != nil {
		return "the supervisor's stderr is unreadable"
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err == nil && info.Size() > maxSaid {
		_, _ = f.Seek(-maxSaid, io.SeekEnd)
	}
	body, _ := io.ReadAll(io.LimitReader(f, maxSaid))
	body = bytes.TrimSpace(body)
	if i := bytes.LastIndexByte(body, '\n'); i >= 0 {
		body = body[i+1:]
	}
	if len(body) == 0 {
		return "the supervisor said nothing"
	}
	return string(body)
}
