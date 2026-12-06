package macverify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var errHelperAbandoned = errors.New("slot-run is still running")

type launcher interface {
	prepare(ctx context.Context, slot, jobID, workdir string, profile []byte, caches jobCaches) (preparedJob, error)
	run(req runRequest, output io.Writer) (<-chan runOutcome, error)
	reap(ctx context.Context, slot string) (int, error)
	cleanup(ctx context.Context, slot, jobID string) error
	ownsProcess(uid int) (bool, error)
}

type jobCaches struct {
	Swift string
	Go    string
}

type preparedJob struct {
	Root   string
	UID    int
	Home   string
	Tmp    string
	Cache  string
	Caches jobCaches
	Ports  slotPortSet
}

type runRequest struct {
	Slot   string
	JobID  string
	Env    []string
	Params []string
	Argv   []string
}

type runOutcome struct {
	ExitCode int
	Err      error
}

const (
	sudoPath        = "/usr/bin/sudo"
	maxHelperReport = 64 << 10
)

type sudoLauncher struct {
	helper    string
	waitDelay time.Duration
}

func (l sudoLauncher) command(op string, args ...string) *exec.Cmd {
	return exec.Command(sudoPath, append([]string{"-n", l.helper, op}, args...)...) //nolint:gosec // G204: fixed helper path; slot-run validates every argument
}

func (l sudoLauncher) invoke(ctx context.Context, stdin []byte, op string, args ...string) ([]byte, error) {
	cmd := l.command(op, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	stdout := procbound.NewTailBuffer(maxHelperReport)
	stderr := procbound.NewTailBuffer(maxHelperReport)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = l.waitDelay
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start slot-run %s: %w", op, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return nil, fmt.Errorf("slot-run %s: %w: %s", op, err, bytes.TrimSpace(stderr.Bytes()))
		}
		return stdout.Bytes(), nil
	case <-ctx.Done():
		return nil, fmt.Errorf("slot-run %s: %w: %w", op, errHelperAbandoned, ctx.Err())
	}
}

func (l sudoLauncher) prepare(ctx context.Context, slot, jobID, workdir string, profile []byte, caches jobCaches) (preparedJob, error) {
	args := []string{slot, jobID, workdir}
	if caches.Swift != "" {
		args = append(args, "swift="+caches.Swift)
	}
	if caches.Go != "" {
		args = append(args, "go="+caches.Go)
	}
	out, err := l.invoke(ctx, profile, "prepare", args...)
	if err != nil {
		return preparedJob{}, err
	}
	return parsePrepared(out)
}

func (l sudoLauncher) run(req runRequest, output io.Writer) (<-chan runOutcome, error) {
	args := make([]string, 0, 3+len(req.Env)+len(req.Params)+len(req.Argv))
	args = append(args, req.Slot, req.JobID)
	args = append(args, req.Env...)
	args = append(args, req.Params...)
	args = append(args, "--")
	args = append(args, req.Argv...)
	cmd := l.command("run", args...)
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = l.waitDelay
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start slot-run run: %w", err)
	}
	done := make(chan runOutcome, 1)
	go func() { done <- outcomeOf(cmd.Wait()) }()
	return done, nil
}

func outcomeOf(err error) runOutcome {
	if err == nil {
		return runOutcome{}
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return runOutcome{ExitCode: -1}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if exit.ExitCode() == helperRefused {
			return runOutcome{Err: fmt.Errorf("slot-run refused the run (exit %d)", helperRefused)}
		}
		return runOutcome{ExitCode: exit.ExitCode()}
	}
	return runOutcome{Err: fmt.Errorf("slot-run run: %w", err)}
}

func (l sudoLauncher) reap(ctx context.Context, slot string) (int, error) {
	out, err := l.invoke(ctx, nil, "reap", slot)
	if err != nil {
		return 0, err
	}
	fields, err := parseReport(out, "uid")
	if err != nil {
		return 0, err
	}
	return parseUID(fields["uid"])
}

func (l sudoLauncher) cleanup(ctx context.Context, slot, jobID string) error {
	_, err := l.invoke(ctx, nil, "cleanup", slot, jobID)
	return err
}

func (sudoLauncher) ownsProcess(uid int) (bool, error) { return uidOwnsProcess(uid) }

func parsePrepared(out []byte) (preparedJob, error) {
	fields, err := parseReport(out, "root", "uid", "home", "tmp", "cache", "ports", "swift_cache", "go_cache")
	if err != nil {
		return preparedJob{}, err
	}
	uid, err := parseUID(fields["uid"])
	if err != nil {
		return preparedJob{}, err
	}
	for _, key := range []string{"root", "home", "tmp", "cache"} {
		path := fields[key]
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return preparedJob{}, fmt.Errorf("slot-run reported %s %q, not a clean absolute path", key, path)
		}
	}
	var caches [2]string
	for i, key := range []string{"swift_cache", "go_cache"} {
		switch value := fields[key]; {
		case value == "none":
		case swiftCacheKeyPattern.MatchString(value):
			caches[i] = value
		default:
			return preparedJob{}, fmt.Errorf("slot-run reported %s %q, not none or a cache key", key, value)
		}
	}
	ports, err := parsePorts(fields["ports"])
	if err != nil {
		return preparedJob{}, err
	}
	return preparedJob{
		Root: fields["root"], UID: uid, Home: fields["home"], Tmp: fields["tmp"], Cache: fields["cache"],
		Caches: jobCaches{Swift: caches[0], Go: caches[1]}, Ports: ports,
	}, nil
}

func parsePorts(s string) (slotPortSet, error) {
	var set slotPortSet
	parts := strings.Split(s, ",")
	if len(parts) != len(set) {
		return set, fmt.Errorf("slot-run reported ports %q, not %d ports", s, len(set))
	}
	for i, part := range parts {
		port, err := strconv.Atoi(part)
		if err != nil || port < minReservedPort || port > 65535 || strconv.Itoa(port) != part {
			return set, fmt.Errorf("slot-run reported ports %q, not %d ports", s, len(set))
		}
		set[i] = port
	}
	return set, nil
}

func parseReport(out []byte, keys ...string) (map[string]string, error) {
	fields := make(map[string]string, len(keys))
	for line := range strings.Lines(string(out)) {
		key, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		if !ok {
			return nil, fmt.Errorf("slot-run report line %q is not key=value", line)
		}
		if _, dup := fields[key]; dup {
			return nil, fmt.Errorf("slot-run reported %s twice", key)
		}
		fields[key] = value
	}
	if len(fields) != len(keys) {
		return nil, fmt.Errorf("slot-run reported %d fields, want %v", len(fields), keys)
	}
	for _, key := range keys {
		if _, ok := fields[key]; !ok {
			return nil, fmt.Errorf("slot-run report is missing %s", key)
		}
	}
	return fields, nil
}

func parseUID(s string) (int, error) {
	uid, err := strconv.Atoi(s)
	if err != nil || uid <= 0 || strconv.Itoa(uid) != s {
		return 0, fmt.Errorf("slot-run reported uid %q, not a positive integer", s)
	}
	return uid, nil
}
