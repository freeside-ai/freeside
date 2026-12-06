package gitrun

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

func Baseline() []string {
	return []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "protocol.allow=never",
		"-c", "core.protectHFS=true",
		"-c", "core.protectNTFS=true",
		"-c", "maintenance.auto=false",
		"-c", "gc.auto=0",
	}
}

func TransportBaseline(scheme string) []string {
	config := Baseline()
	return append(config,
		"-c", "protocol."+scheme+".allow=always",
		"-c", "credential.helper=",
		"-c", "http.followRedirects=false",
		"-c", "push.followTags=false",
		"-c", "fetch.recurseSubmodules=false",
		"-c", "transfer.fsckObjects=true",
	)
}

type GitError struct {
	Args   []string
	Stderr string
	Class  error
	Err    error
}

func (e *GitError) Error() string {
	return fmt.Sprintf("git %s: %v: %s", strings.Join(e.Args, " "), e.Err, strings.TrimSpace(e.Stderr))
}

func (e *GitError) Is(target error) bool { return target == e.Class }

func (e *GitError) Unwrap() error { return e.Err }

type Options struct {
	GitPath     string
	Scratch     string
	ConfigExtra []string
	EnvExtra    []string
	Class       error
}

type Runner struct {
	gitPath string
	dir     string
	config  []string
	env     []string
	class   error
	format  string
}

func New(opts Options) (*Runner, error) {
	home := filepath.Join(opts.Scratch, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, fmt.Errorf("create scratch home: %w", err)
	}
	gitPath := opts.GitPath
	if gitPath == "" {
		gitPath = "git"
	}
	return &Runner{
		gitPath: gitPath,
		dir:     opts.Scratch,
		config:  append([]string(nil), opts.ConfigExtra...),
		env: append([]string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + home,
			"XDG_CONFIG_HOME=" + home,
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_CONFIG_SYSTEM=" + os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_TERMINAL_PROMPT=0",
			"GIT_OPTIONAL_LOCKS=0",
			"GIT_NO_REPLACE_OBJECTS=1",
			"LC_ALL=C",
		}, opts.EnvExtra...),
		class: opts.Class,
	}, nil
}

func (r *Runner) PinCheckout(ctx context.Context, checkoutDir string) (string, error) {
	out, err := r.Run(ctx, nil, "-C", checkoutDir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	r.env = append(r.env,
		"GIT_DIR="+strings.TrimSpace(string(out)),
		"GIT_INDEX_FILE="+filepath.Join(r.dir, "index"),
	)
	format, err := r.Run(ctx, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return "", err
	}
	r.format = strings.TrimSpace(string(format))
	return r.format, nil
}

func (r *Runner) Run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	var stdout bytes.Buffer
	if err := r.RunTo(ctx, stdin, &stdout, args...); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

func (r *Runner) RunTo(ctx context.Context, stdin io.Reader, w io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, r.gitPath, r.argv(args)...) //nolint:gosec // G204: callers supply fixed daemon plumbing argv; candidate bytes travel through stdin or audited stores
	cmd.Dir = r.dir
	cmd.Env = r.env
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &stderr
	if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
		return &GitError{Args: args, Stderr: stderr.String(), Class: r.class, Err: err}
	}
	return nil
}

func (r *Runner) argv(args []string) []string {
	baseline := Baseline()
	argv := make([]string, 0, len(baseline)+len(r.config)+len(args))
	argv = append(argv, baseline...)
	argv = append(argv, r.config...)
	return append(argv, args...)
}
