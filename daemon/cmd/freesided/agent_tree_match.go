package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var deputyAgentTreePaths = []string{"policy/agents", "policy/fragments", "policy/lineup", "policy/agents.lock"}

func agentTreeMatches(ctx context.Context, patch, checkout, commit, scratch string) (bool, error) {
	const limit = 1 << 20
	format, err := runIsolatedGit(ctx, checkout, limit, "rev-parse", "--show-object-format")
	if err != nil {
		return false, fmt.Errorf("read the checkout's object format: %w", err)
	}
	if err := os.RemoveAll(scratch); err != nil {
		return false, err
	}
	if _, err := runIsolatedGit(ctx, filepath.Dir(scratch), limit,
		"init", "-q", "--object-format="+strings.TrimSpace(string(format)), scratch); err != nil {
		return false, fmt.Errorf("create the scratch repository: %w", err)
	}
	if _, err := runIsolatedGit(ctx, scratch, limit, "apply", "--index", patch); err != nil {
		return false, fmt.Errorf("apply the emitted patch: %w", err)
	}
	emitted, err := runIsolatedGit(ctx, scratch, limit, "write-tree")
	if err != nil {
		return false, fmt.Errorf("write the emitted tree: %w", err)
	}
	want, err := runIsolatedGit(ctx, scratch, limit,
		append([]string{"ls-tree", strings.TrimSpace(string(emitted)), "--"}, deputyAgentTreePaths...)...)
	if err != nil {
		return false, fmt.Errorf("list the emitted tree: %w", err)
	}
	have, err := runIsolatedGit(ctx, checkout, limit,
		append([]string{"ls-tree", commit, "--"}, deputyAgentTreePaths...)...)
	if err != nil {
		return false, nil
	}
	return bytes.Equal(want, have), nil
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func runIsolatedGit(ctx context.Context, checkout string, limit int, args ...string) ([]byte, error) {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.DevNull,
		"XDG_CONFIG_HOME=" + os.DevNull,
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_NO_LAZY_FETCH=1",
		"LC_ALL=C",
	}
	return runBoundedGit(ctx, checkout, limit, env, args...)
}

func runBoundedGit(ctx context.Context, checkout string, limit int, env []string, args ...string) ([]byte, error) {
	argv := append([]string{"-C", checkout}, args...)
	command := osexec.CommandContext(ctx, "git", argv...) //nolint:gosec // G204: fixed git verb argv carries validated repo coordinates as separate opaque arguments
	command.Env = env
	stdout := &boundedOutput{max: limit}
	stderr := &boundedOutput{max: 64 << 10}
	command.Stdout = stdout
	command.Stderr = stderr
	if err := procbound.Run(command, procbound.DefaultWaitDelay); err != nil {
		return nil, err
	}
	if stdout.truncated || stderr.truncated {
		return nil, errors.New("git observation exceeded limit")
	}
	return stdout.buf.Bytes(), nil
}

type boundedOutput struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (o *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	if o.buf.Len() >= o.max {
		o.truncated = true
		return n, nil
	}
	remaining := o.max - o.buf.Len()
	if len(p) > remaining {
		o.truncated = true
		p = p[:remaining]
	}
	_, _ = o.buf.Write(p)
	return n, nil
}
