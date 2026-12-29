package publish

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var ErrGitTransport = errors.New("git transport invocation failed")

type TransportRefusal string

const (
	RefusalStaleLease     TransportRefusal = "stale-lease"
	RefusalNonFastForward TransportRefusal = "non-fast-forward"
	RefusalAuth           TransportRefusal = "auth"
	RefusalUnknown        TransportRefusal = "unknown"
)

var AllTransportRefusals = []TransportRefusal{
	RefusalStaleLease,
	RefusalNonFastForward,
	RefusalAuth,
	RefusalUnknown,
}

func (r TransportRefusal) valid() bool {
	switch r {
	case RefusalStaleLease, RefusalNonFastForward, RefusalAuth, RefusalUnknown:
		return true
	default:
		return false
	}
}

type TransportGitError struct {
	Args     []string
	ExitCode int
	Refusal  TransportRefusal
	Err      error
}

func (e *TransportGitError) Error() string {
	if e.ExitCode == -1 && e.Err != nil {
		return fmt.Sprintf("git %s: exit -1 (%v): %s", strings.Join(e.Args, " "), e.Err, e.Refusal)
	}
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.Args, " "), e.ExitCode, e.Refusal)
}

func (e *TransportGitError) Is(target error) bool { return target == ErrGitTransport }

func (e *TransportGitError) Unwrap() error { return e.Err }

func classifyTransportFailure(stdout, stderr []byte) TransportRefusal {
	for _, line := range strings.Split(string(stdout), "\n") {
		if strings.HasPrefix(line, "!") && strings.Contains(line, "stale info") {
			return RefusalStaleLease
		}
	}
	combined := string(stdout) + "\n" + string(stderr)
	switch {
	case strings.Contains(combined, "non-fast-forward"):
		return RefusalNonFastForward
	case strings.Contains(combined, "could not read Username"),
		strings.Contains(combined, "Authentication failed"),
		strings.Contains(combined, "The requested URL returned error: 401"),
		strings.Contains(combined, "The requested URL returned error: 403"),
		strings.Contains(combined, "Permission") && strings.Contains(combined, "denied"):
		return RefusalAuth
	default:
		return RefusalUnknown
	}
}

type netRunner struct {
	gitPath       string
	dir           string
	credentialDir string
	env           []string
	scheme        string
	pinned        bool
}

func transportConfig(scheme string) []string {
	return gitrun.TransportBaseline(scheme)
}

func transportSchemeValid(scheme string) bool {
	return scheme == "https" || scheme == "file"
}

func newNetRunner(gitPath, scratch, credentialDir, scheme string) (*netRunner, error) {
	if !transportSchemeValid(scheme) {
		return nil, fmt.Errorf("transport scheme %q is not allowed", scheme)
	}
	home := filepath.Join(scratch, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, fmt.Errorf("create scratch home: %w", err)
	}
	return &netRunner{
		gitPath:       gitPath,
		dir:           scratch,
		credentialDir: credentialDir,
		scheme:        scheme,
		env: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + home,
			"XDG_CONFIG_HOME=" + home,
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_CONFIG_SYSTEM=" + os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_TERMINAL_PROMPT=0",
			"GIT_ASKPASS=" + os.DevNull,
			"GIT_OPTIONAL_LOCKS=0",
			"GIT_NO_REPLACE_OBJECTS=1",
			"LC_ALL=C",
		},
	}, nil
}

func (r *netRunner) pinRepo(ctx context.Context, checkoutDir string) error {
	out, _, err := r.run(ctx, nil, "-C", checkoutDir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	gitDir, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return fmt.Errorf("resolve git dir: %w", err)
	}
	wantDir, err := filepath.EvalSymlinks(checkoutDir)
	if err != nil {
		return fmt.Errorf("resolve checkout dir: %w", err)
	}
	if gitDir != filepath.Join(wantDir, ".git") {
		return fmt.Errorf("checkout %s resolved to foreign git dir %s: %w", checkoutDir, gitDir, ErrGitTransport)
	}
	r.env = append(r.env,
		"GIT_DIR="+gitDir,
		"GIT_INDEX_FILE="+filepath.Join(r.dir, "index"),
	)
	r.pinned = true
	format, _, err := r.run(ctx, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	if f := strings.TrimSpace(string(format)); f != "sha1" {
		return fmt.Errorf("checkout object format %q: %w", f, ErrGitTransport)
	}
	return nil
}

const transportRepoKey = "freeside.transport.repo"

var pristineConfigKeys = map[string]bool{
	"core.bare":                    true,
	"core.filemode":                true,
	"core.ignorecase":              true,
	"core.logallrefupdates":        true,
	"core.precomposeunicode":       true,
	"core.repositoryformatversion": true,
	"core.symlinks":                true,
	"core.worktree":                true,
	"extensions.objectformat":      true,
	transportRepoKey:               true,
}

func (r *netRunner) assertPristineConfig(ctx context.Context) error {
	out, _, err := r.run(ctx, nil, "config", "--local", "--list", "--name-only", "-z")
	if err != nil {
		return err
	}
	for _, key := range strings.Split(string(out), "\x00") {
		if key == "" {
			continue
		}
		if !pristineConfigKeys[strings.ToLower(key)] {
			return fmt.Errorf("checkout config carries non-daemon key %q: %w", key, ErrGitTransport)
		}
	}
	return nil
}

func (r *netRunner) argv(args ...string) []string {
	config := transportConfig(r.scheme)
	argv := make([]string, 0, len(config)+len(args))
	argv = append(argv, config...)
	return append(argv, args...)
}

func (r *netRunner) run(ctx context.Context, tok *InstallationToken, args ...string) (stdout, stderr []byte, err error) {
	return r.runGuarded(ctx, tok, nil, args...)
}

func (r *netRunner) runGuarded(ctx context.Context, tok *InstallationToken, guard func(func() error) error, args ...string) (stdout, stderr []byte, err error) {
	env := r.env
	if tok != nil {
		config, writeErr := writeCredentialConfig(r.credentialDir, *tok)
		if writeErr != nil {
			return nil, nil, &TransportGitError{Args: args, ExitCode: -1, Refusal: RefusalUnknown, Err: writeErr}
		}
		defer func() {
			if removeErr := os.Remove(config); removeErr != nil {
				stdout, stderr = nil, nil
				err = errors.Join(err, &TransportGitError{
					Args: args, ExitCode: -1, Refusal: RefusalUnknown,
					Err: fmt.Errorf("remove credential config: %w", removeErr),
				})
			}
		}()
		env = credentialEnv(r.env, config)
	}
	cmd := exec.CommandContext(ctx, r.gitPath, r.argv(args...)...) //nolint:gosec // G204: fixed transport argv from daemon-validated refs and SHAs; the token travels in a config file the child's GIT_CONFIG_GLOBAL names, never as an argument
	cmd.Dir = r.dir
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	var runErr error
	if guard == nil {
		runErr = procbound.Run(cmd, procbound.DefaultWaitDelay)
	} else {
		procbound.Bind(cmd, procbound.DefaultWaitDelay)
		if err := guard(cmd.Start); err != nil {
			return nil, nil, err
		}
		runErr = cmd.Wait()
		procbound.Reap(cmd)
	}
	if runErr != nil {
		return nil, nil, &TransportGitError{
			Args:     args,
			ExitCode: cmd.ProcessState.ExitCode(),
			Refusal:  classifyTransportFailure(outBuf.Bytes(), errBuf.Bytes()),
			Err:      runErr,
		}
	}
	return outBuf.Bytes(), errBuf.Bytes(), nil
}

func (r *netRunner) runTo(ctx context.Context, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, r.gitPath, r.argv(args...)...) //nolint:gosec // G204: fixed transport argv from daemon-validated SHAs
	cmd.Dir = r.dir
	cmd.Env = r.env
	procbound.Bind(cmd, procbound.DefaultWaitDelay)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return &TransportGitError{
			Args: args, ExitCode: -1, Refusal: RefusalUnknown, Err: err,
		}
	}
	if err := cmd.Start(); err != nil {
		return &TransportGitError{
			Args: args, ExitCode: -1, Refusal: RefusalUnknown, Err: err,
		}
	}
	defer procbound.Reap(cmd)
	if _, copyErr := io.Copy(stdout, stdoutPipe); copyErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		exitCode := -1
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		return &TransportGitError{
			Args:     args,
			ExitCode: exitCode,
			Refusal:  classifyTransportFailure(nil, errBuf.Bytes()),
			Err:      copyErr,
		}
	}
	if runErr := cmd.Wait(); runErr != nil {
		exitCode := -1
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		return &TransportGitError{
			Args:     args,
			ExitCode: exitCode,
			Refusal:  classifyTransportFailure(nil, errBuf.Bytes()),
			Err:      runErr,
		}
	}
	return nil
}

func (r *netRunner) interact(
	ctx context.Context,
	interaction func(io.Writer, io.Reader) error,
	args ...string,
) error {
	cmd := exec.CommandContext(ctx, r.gitPath, r.argv(args...)...) //nolint:gosec // G204: fixed plumbing argv; validated object IDs travel over stdin
	cmd.Dir = r.dir
	cmd.Env = r.env
	procbound.Bind(cmd, procbound.DefaultWaitDelay)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return &TransportGitError{Args: args, ExitCode: -1, Refusal: RefusalUnknown, Err: err}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return &TransportGitError{Args: args, ExitCode: -1, Refusal: RefusalUnknown, Err: err}
	}
	if err := cmd.Start(); err != nil {
		return &TransportGitError{Args: args, ExitCode: -1, Refusal: RefusalUnknown, Err: err}
	}
	defer procbound.Reap(cmd)
	interactionErr := interaction(stdin, stdout)
	closeErr := stdin.Close()
	if interactionErr != nil || closeErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		cause := interactionErr
		if cause == nil {
			cause = closeErr
		}
		exitCode := -1
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		return &TransportGitError{
			Args: args, ExitCode: exitCode,
			Refusal: classifyTransportFailure(nil, errBuf.Bytes()), Err: cause,
		}
	}
	if runErr := cmd.Wait(); runErr != nil {
		exitCode := -1
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		return &TransportGitError{
			Args: args, ExitCode: exitCode,
			Refusal: classifyTransportFailure(nil, errBuf.Bytes()), Err: runErr,
		}
	}
	return nil
}

func (r *netRunner) runAuthed(ctx context.Context, tok InstallationToken, args ...string) (stdout, stderr []byte, err error) {
	if r.pinned {
		if err := r.assertPristineConfig(ctx); err != nil {
			return nil, nil, err
		}
	}
	return r.run(ctx, &tok, args...)
}

func writeCredentialConfig(dir string, tok InstallationToken) (string, error) {
	if dir == "" {
		return "", errors.New("transport has no credential directory")
	}
	f, err := os.CreateTemp(dir, "git-auth-*.config")
	if err != nil {
		return "", fmt.Errorf("create credential config: %w", err)
	}
	path := f.Name()
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok.Token.Reveal()))
	_, err = io.WriteString(f, "[http]\n\textraHeader = Authorization: Basic "+basic+"\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", errors.Join(fmt.Errorf("write credential config: %w", err), os.Remove(path))
	}
	return path, nil
}

func credentialEnv(base []string, config string) []string {
	env := make([]string, 0, len(base))
	for _, e := range base {
		if strings.HasPrefix(e, "GIT_CONFIG_GLOBAL=") {
			e = "GIT_CONFIG_GLOBAL=" + config
		}
		env = append(env, e)
	}
	return env
}
