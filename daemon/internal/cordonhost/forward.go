package cordonhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

type ForwardConfig struct {
	SSH                  string
	Address, Account     string
	HostKeyAlias         string
	KnownHosts, Identity string
	LocalSocket          string
	RemoteSocket         string
	Home                 string
}

func ForwardArgs(cfg ForwardConfig) ([]string, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	host, port, err := ParseAddress(cfg.Address)
	if err != nil {
		return nil, err
	}
	args := []string{
		"-F", "none", "-N", "-T",
		"-o", "BatchMode=yes",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-o", "GSSAPIAuthentication=no",
		"-o", "HostbasedAuthentication=no",
		"-o", "PreferredAuthentications=publickey",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + quoted(cfg.KnownHosts),
		"-o", "GlobalKnownHostsFile=none",
		"-o", "HostKeyAlias=" + cfg.HostKeyAlias,
		"-o", "HostKeyAlgorithms=" + ed25519KeyType,
		"-o", "CheckHostIP=no",
		"-o", "VerifyHostKeyDNS=no",
		"-o", "UpdateHostKeys=no",
		"-o", "IdentitiesOnly=yes",
		"-o", "IdentityFile=" + quoted(cfg.Identity),
		"-o", "IdentityAgent=none",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "ProxyCommand=none",
		"-o", "ProxyJump=none",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "StreamLocalBindUnlink=yes",
		"-o", "StreamLocalBindMask=0177",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ConnectTimeout=10",
		"-l", cfg.Account,
	}
	if port != "" {
		args = append(args, "-p", port)
	}
	return append(args, "-L", cfg.LocalSocket+":"+cfg.RemoteSocket, "--", host), nil
}

func quoted(path string) string { return `"` + path + `"` }

func (cfg ForwardConfig) check() error {
	for name, path := range map[string]string{
		"ssh": cfg.SSH, "known hosts": cfg.KnownHosts, "identity": cfg.Identity,
		"local socket": cfg.LocalSocket, "remote socket": cfg.RemoteSocket, "home": cfg.Home,
	} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path ||
			strings.ContainsAny(path, ":\"'\\%$") || strings.ContainsFunc(path, unicode.IsControl) {
			return fmt.Errorf("cordonhost: the forward's %s path %q must be clean and absolute, "+
				"with no colon, quote, backslash, percent or dollar sign, or control character", name, path)
		}
	}
	if len(cfg.LocalSocket) >= maxSocketPath {
		return fmt.Errorf("cordonhost: the forward's local socket %q is longer than a Unix socket's %d-byte path", cfg.LocalSocket, maxSocketPath)
	}
	if !validAlias(cfg.HostKeyAlias) {
		return fmt.Errorf("cordonhost: host key alias %q", cfg.HostKeyAlias)
	}
	return CheckAccount(cfg.Account)
}

const (
	forwardMinBackoff  = time.Second
	forwardMaxBackoff  = time.Minute
	forwardStableAfter = time.Minute
	forwardPoll        = 100 * time.Millisecond
	forwardStderrBytes = 4 << 10
)

type startFunc func(ctx context.Context, program string, args, env []string, stderr io.Writer) (wait func() error, err error)

type Forward struct {
	cfg     ForwardConfig
	args    []string
	start   startFunc
	onState func(up bool)
	logger  *slog.Logger

	mu sync.Mutex
	up bool
}

func NewForward(cfg ForwardConfig, onState func(up bool), logger *slog.Logger) (*Forward, error) {
	args, err := ForwardArgs(cfg)
	if err != nil {
		return nil, err
	}
	if onState == nil {
		onState = func(bool) {}
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Forward{cfg: cfg, args: args, start: startProcess, onState: onState, logger: logger}, nil
}

func (f *Forward) Up() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up
}

func (f *Forward) Run(ctx context.Context) {
	defer func() { _ = os.Remove(f.cfg.LocalSocket) }()
	backoff := forwardMinBackoff
	for {
		started := time.Now()
		err := f.once(ctx)
		f.report(false)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= forwardStableAfter {
			backoff = forwardMinBackoff
		}
		f.logger.Warn("the execution host's ssh forward exited; restarting",
			"host", f.cfg.HostKeyAlias, "after", backoff, "error", err)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(2*backoff, forwardMaxBackoff)
	}
}

func (f *Forward) once(ctx context.Context) error {
	if err := os.Remove(f.cfg.LocalSocket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the forward's old socket: %w", err)
	}
	stderr := procbound.NewTailBuffer(forwardStderrBytes)
	wait, err := f.start(ctx, f.cfg.SSH, f.args, toolEnv(f.cfg.Home), stderr)
	if err != nil {
		return fmt.Errorf("start ssh: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- wait() }()
	poll := time.NewTicker(forwardPoll)
	defer poll.Stop()
	for {
		select {
		case err := <-exited:
			if tail := strings.TrimSpace(string(stderr.Bytes())); tail != "" {
				err = fmt.Errorf("%w: %s", err, boundText(tail))
			}
			return err
		case <-poll.C:
			if !f.Up() && bound(f.cfg.LocalSocket) {
				f.report(true)
			}
		}
	}
}

func bound(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSocket != 0
}

func (f *Forward) report(up bool) {
	f.mu.Lock()
	changed := f.up != up
	f.up = up
	f.mu.Unlock()
	if changed {
		f.onState(up)
	}
}

func startProcess(ctx context.Context, program string, args, env []string, stderr io.Writer) (func() error, error) {
	cmd := osexec.CommandContext(ctx, program, args...) //nolint:gosec // G204: the fixed ssh argv ForwardArgs builds
	cmd.Env = env
	cmd.Stderr = stderr
	procbound.Bind(cmd, 0)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() error {
		err := cmd.Wait()
		procbound.Reap(cmd)
		return err
	}, nil
}
