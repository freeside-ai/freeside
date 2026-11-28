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

// ForwardConfig is one host's SSH socket forward: a Unix socket on the
// daemon's host that ssh carries to the launcher's socket on the host.
type ForwardConfig struct {
	// SSH is the ssh program, SSH outside tests.
	SSH string
	// Address is the host's address from its record, and Account the run
	// account the forward logs in as.
	Address, Account string
	// HostKeyAlias is the name the pinned key is filed under in
	// KnownHosts: the host's id.
	HostKeyAlias string
	// KnownHosts holds only the host's pinned key (WriteKnownHosts), and
	// Identity is the daemon's private key.
	KnownHosts, Identity string
	// LocalSocket is the forward's socket on the daemon's host, which the
	// launcher's client dials. It must sit under a protected root, so no
	// cordoned run on the daemon's host can connect to it.
	LocalSocket string
	// RemoteSocket is the launcher's socket on the host.
	RemoteSocket string
	// Home is ssh's HOME, a directory of the daemon's own. ssh finds ~ from
	// the account's passwd entry, not HOME, so it is -F none and the
	// explicit known-hosts and identity files that keep the account's
	// ~/.ssh out; HOME only keeps the daemon's environment out.
	Home string
}

// ForwardArgs is the forward's whole argv after the program, fixed but for
// cfg's values. Each option is set for a reason:
//
//   - -F none reads no user or system configuration file, so nothing
//     outside this list (a ProxyCommand, a LocalCommand, a Match block)
//     changes what ssh does.
//   - -N and -T run no remote command, request no terminal, and so run no
//     login shell on the host; nothing follows the host after --.
//   - BatchMode, PasswordAuthentication, KbdInteractiveAuthentication,
//     GSSAPIAuthentication, HostbasedAuthentication, and
//     PreferredAuthentications leave the daemon's key as the only way in,
//     and never prompt.
//   - StrictHostKeyChecking=yes against UserKnownHostsFile, with
//     GlobalKnownHostsFile=none, HostKeyAlias, HostKeyAlgorithms,
//     CheckHostIP=no, VerifyHostKeyDNS=no, and UpdateHostKeys=no, accepts
//     the one pinned ed25519 key and no other, never learns a new one,
//     and never rewrites the file.
//   - IdentitiesOnly, IdentityFile, and IdentityAgent=none offer only the
//     daemon's key, never an agent's.
//   - ForwardAgent, ForwardX11, PermitLocalCommand, ControlMaster,
//     ControlPath, ProxyCommand, and ProxyJump turn off everything that
//     would carry more than the one socket or start another program.
//   - ExitOnForwardFailure makes a forward ssh can't bind exit, so the
//     restart loop sees it. StreamLocalBindUnlink replaces a socket an
//     earlier forward left, and StreamLocalBindMask=0177 makes it 0600.
//   - ServerAliveInterval and ServerAliveCountMax end a forward whose host
//     stopped answering in about 45 seconds, and ConnectTimeout bounds the
//     dial.
//
// ClearAllForwardings is left out: it clears -L too.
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

// quoted is a path as an -o value: ssh splits a value on whitespace
// unless it is quoted, and an installed daemon's state directory sits
// under "Application Support". check has refused every character a quoted
// value could not carry as itself.
func quoted(path string) string { return `"` + path + `"` }

// check refuses a configuration ssh could read as more than it says: a
// path that isn't clean and absolute, or that holds a colon (the -L
// separator), a quote or backslash (which would end or escape quoting), a
// percent sign or dollar sign (which ssh expands in these paths), or a
// control character.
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

// The forward's restart backoff: it starts at forwardMinBackoff, doubles to
// forwardMaxBackoff, and resets once a forward stayed up forwardStableAfter.
const (
	forwardMinBackoff  = time.Second
	forwardMaxBackoff  = time.Minute
	forwardStableAfter = time.Minute
	// forwardPoll is how often a started forward's local socket is looked
	// for: ssh binds it only once it has authenticated the host.
	forwardPoll = 100 * time.Millisecond
	// forwardStderrBytes bounds the ssh diagnostics a forward's exit logs.
	forwardStderrBytes = 4 << 10
)

// startFunc starts program and returns a wait that reports its exit.
// Canceling ctx kills it. It is the forward's test seam.
type startFunc func(ctx context.Context, program string, args, env []string, stderr io.Writer) (wait func() error, err error)

// Forward runs one host's ssh socket forward and restarts it whenever it
// exits.
//
// Tier A: it builds the transport a launch's token crosses, and holds it
// to the pinned host key.
type Forward struct {
	cfg     ForwardConfig
	args    []string
	start   startFunc
	onState func(up bool)
	logger  *slog.Logger

	mu sync.Mutex
	up bool
}

// NewForward checks cfg. onState hears each change of whether the forward
// is up: true once ssh has bound the local socket, false once it exits.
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

// Up reports whether the forward's ssh is running with its socket bound.
func (f *Forward) Up() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up
}

// Run keeps the forward running until ctx ends, then kills it and removes
// the local socket. A forward that exits is started again after the
// backoff; a launch whose connection it carried returns detached and
// stays open for recovery.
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

// once runs ssh until it exits, reporting the forward up once its local
// socket appears.
func (f *Forward) once(ctx context.Context) error {
	// A socket left behind would read as bound before ssh binds its own.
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

// startProcess starts program in its own process group, which canceling
// ctx kills whole.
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
