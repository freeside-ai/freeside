package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

// onboardRoute is the prod-only control socket route that runs freesided
// onboard under the daemon's held App authority writer lock (issue #3219).
const onboardRoute = "/onboard"

// onboardStreamWriteTimeout bounds each socket write before cancellation so a
// suspended or non-reading CLI cannot stall a build progress log, fault
// notice, or final result frame indefinitely and hold the onboarding slot,
// build gate, or memory reservation, while staying generous enough that a
// slow local reader is not cut off.
const onboardStreamWriteTimeout = 30 * time.Second

// onboardCancelWriteGrace bounds each socket write after an /onboard command's
// context ends so a canceled command that takes longer than the grace to
// unwind still delivers teardown stderr and its final result frame, while a
// client that stopped reading cannot hang daemon shutdown.
const onboardCancelWriteGrace = 500 * time.Millisecond

// onboardDaemonPassRetryInterval bounds repeated on-demand janitor passes
// during an in-daemon onboarding wait. Each pass lists every App installation
// and mints and revokes a token per installation with durable audit records, so
// requesting a pass every installPollInterval over an hour- or day-long wait
// would spend the daemon's GitHub quota and risk withdrawing coverage from
// served projects. The first pass in a wait still uses installPollInterval so
// an already-granted installation resolves promptly.
const onboardDaemonPassRetryInterval = 15 * time.Second

// onboardControlDeps holds test hooks for POST /onboard; its zero value uses
// production defaults.
type onboardControlDeps struct {
	cancelWriteGrace time.Duration
	setWriteDeadline func(*http.ResponseController, time.Time) error
}

// onboardStreamEvent is one newline-delimited frame sent on /onboard: either a
// live stderr chunk while onboarding runs, or the final commandOutput carrying
// stdout and any terminal error.
type onboardStreamEvent struct {
	Stderr string         `json:"stderr,omitempty"`
	Result *commandOutput `json:"result,omitempty"`
}

// errOnboardRouteUnavailable marks a control socket that does not serve
// /onboard (a deputy, a non-prod daemon, or an older daemon), so the CLI falls
// back to the "stop the daemon first" refusal.
var errOnboardRouteUnavailable = errors.New("daemon does not serve /onboard")

// errOnboardDialFailed marks a transport failure contacting the advertised
// control socket while the caller's context is still live (for example a stale
// .control.json while an offline command holds the lock), so the CLI adds the
// "stop the daemon first" instruction around it.
var errOnboardDialFailed = errors.New("contact running daemon")

// registerOnboardRoute serves POST /onboard on an executing prod's control
// socket.
//
// Tier A gate: before any write, the handler re-checks that the daemon runs an
// executing Claude composition (host != nil), that the envelope and parsed -db
// match this daemon's database, that -repository-id is not already served by
// this daemon, that -state-dir, -credentials-dir, -git, -container, and
// -temp-dir agree with what this daemon uses, that -recipe (when given) is a
// regular file outside /dev, that no execution pause or update
// drain is in force (tx.RequireNewWorkOpen), that an image approval has
// image-build wiring (host.Rebuild != nil), that a -no-image project can join
// the binding (operations.CheckNoImageProject), and that no other onboarding
// command is running or unwinding (host.Begin). Every refusal fails closed
// before any write and before writing the streaming response header.
func (p *pairingControl) registerOnboardRoute(mux *http.ServeMux, host *daemoncompose.OnboardHost) {
	mux.HandleFunc("POST "+onboardRoute, func(w http.ResponseWriter, r *http.Request) {
		var envelope controlEnvelope
		if err := strictjson.DecodeReader(r.Body, &envelope, strictjson.RejectInvalidUTF8, maxControlRequestBytes); err != nil ||
			envelope.DBPath != p.dbPath || len(envelope.Payload) == 0 {
			writeControlError(w, errors.New("database path mismatch or invalid request"))
			return
		}
		if host == nil {
			writeControlError(w, fmt.Errorf(
				"onboard: stop the daemon first (%s.daemon.lock is held): "+
					"this daemon runs without execution, so it does not hold the App authority; "+
					"use the stop-and-start procedure",
				p.dbPath))
			return
		}
		args, err := decodeControlPayload[[]string](envelope.Payload)
		if err != nil {
			writeControlError(w, err)
			return
		}
		cfg, err := parseOnboardConfig(args, io.Discard)
		if err != nil {
			writeControlError(w, err)
			return
		}
		cfg, err = validateDaemonOnboardRequest(r.Context(), p.dbPath, host, cfg)
		if err != nil {
			writeControlError(w, err)
			return
		}
		recipe, err := readOnboardRecipe(r.Context(), cfg)
		if err != nil {
			writeControlError(w, err)
			return
		}
		cmdCtx, done, err := host.Begin(r.Context())
		if err != nil {
			if errors.Is(err, daemoncompose.ErrOnboardBusy) {
				writeControlError(w, fmt.Errorf("onboard: %w", err))
				return
			}
			writeControlError(w, fmt.Errorf("onboard: %w; use the stop-and-start procedure once it stops", err))
			return
		}
		defer done()

		runCtx, cancelRun := context.WithCancel(cmdCtx)
		defer cancelRun()

		// Bound each socket write (onboardStreamWriteTimeout while running,
		// cancelWriteGrace once cmdCtx ends) so a suspended or non-reading
		// client cannot hold the onboarding slot, build gate, or daemon
		// shutdown, while a slow reading client or slow teardown still
		// delivers stderr and the final result frame.
		rc := http.NewResponseController(w)
		setWriteDeadline := p.onboardDeps.setWriteDeadline
		if setWriteDeadline == nil {
			setWriteDeadline = (*http.ResponseController).SetWriteDeadline
		}
		deadlines := newOnboardWriteDeadline(
			func() bool { return cmdCtx.Err() != nil },
			p.onboardDeps.cancelWriteGrace,
			func(t time.Time) error { return setWriteDeadline(rc, t) },
			nil,
		)
		stopDeadline := context.AfterFunc(cmdCtx, deadlines.onCancel)
		defer func() {
			stopDeadline()
			deadlines.close()
		}()

		// Stream stderr frames as they arrive, then emit one final Result frame.
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		deadlines.beforeWrite()
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return
		}

		stream := &onboardStreamWriter{
			w:           w,
			flush:       rc.Flush,
			beforeWrite: deadlines.beforeWrite,
			cancel:      cancelRun,
		}
		var out bytes.Buffer
		env := newDaemonOnboardEnv(host, &out, stream)
		runErr := runOnboardWithEnv(runCtx, cfg, args, recipe, env)
		runErr = withIntentRecovery(runErr, args)
		var result commandOutput
		if out.Len() > 8<<20 {
			result.Error = "command output exceeds control limit"
		} else {
			result.Output = out.String()
			if runErr != nil {
				result.Error = runErr.Error()
				result.Kind = controlErrorKind(runErr)
			}
		}
		stream.writeResult(result)
	})
}

// validateDaemonOnboardRequest enforces every pre-flight refusal for in-daemon
// onboarding before any write and resolves defaulted daemon directories/tools
// onto cfg.
func validateDaemonOnboardRequest(
	ctx context.Context, dbPath string, host *daemoncompose.OnboardHost, cfg onboardConfig,
) (onboardConfig, error) {
	reqDB, err := canonicalDatabasePath(cfg.DBPath)
	if err != nil || reqDB != dbPath {
		return onboardConfig{}, errors.New("database path mismatch")
	}
	if host.ServesRepository(cfg.RepositoryID) {
		return onboardConfig{}, fmt.Errorf(
			"onboard: repository %d is already served by this running daemon; "+
				"re-onboarding a served repository needs the stop-and-start procedure "+
				"(freesided execution pause, stop the daemon, run freesided onboard, start, and freesided execution resume)",
			cfg.RepositoryID)
	}
	if err := matchDaemonDir("-state-dir", cfg.StateDir, host.StateDir); err != nil {
		return onboardConfig{}, err
	}
	credsDir := cfg.CredentialsDir
	if credsDir == "" {
		credsDir = filepath.Join(filepath.Dir(cfg.StateDir), "credentials")
	}
	if err := matchDaemonDir("-credentials-dir", credsDir, host.CredentialsDir); err != nil {
		return onboardConfig{}, err
	}
	cfg.StateDir = host.StateDir
	cfg.CredentialsDir = host.CredentialsDir

	if cfg.GitPath != "" {
		if err := matchDaemonTool("-git", cfg.GitPath, host.GitPath); err != nil {
			return onboardConfig{}, err
		}
	}
	cfg.GitPath = host.GitPath

	if cfg.ContainerPath != "" {
		daemonContainer := host.ContainerPath
		if daemonContainer == "" {
			daemonContainer = "container"
		}
		if err := matchDaemonTool("-container", cfg.ContainerPath, daemonContainer); err != nil {
			return onboardConfig{}, err
		}
	}
	cfg.ContainerPath = host.ContainerPath

	if cfg.TempDir != "" {
		if host.TempDir == "" {
			return onboardConfig{}, errors.New(
				"onboard: -temp-dir names a scratch directory this daemon does not use; " +
					"omit -temp-dir or use the stop-and-start procedure")
		}
		if err := matchDaemonDir("-temp-dir", cfg.TempDir, host.TempDir); err != nil {
			return onboardConfig{}, err
		}
	}
	cfg.TempDir = host.TempDir

	if cfg.RecipePath != "" {
		if err := validateDaemonRecipePath(cfg.RecipePath); err != nil {
			return onboardConfig{}, err
		}
	}

	if err := host.Store.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireNewWorkOpen(ctx)
	}); err != nil {
		if store.NewWorkClosed(err) {
			return onboardConfig{}, fmt.Errorf(
				"onboard: %w; wait for the pause or update drain to finish, or use the stop-and-start procedure", err)
		}
		return onboardConfig{}, err
	}
	if !cfg.NoImage && cfg.Approval != "" && host.Rebuild == nil {
		return onboardConfig{}, errors.New(
			"onboard: this daemon has no image-build wiring configured; " +
				"use the stop-and-start procedure to onboard with a project image, or configure build settings and restart")
	}
	// A project the binding cannot join is refused before the installation
	// step asks an account to grant the App anything.
	if cfg.NoImage {
		if err := operations.CheckNoImageProject(
			ctx, host.Store, cfg.Project, cfg.Repository, cfg.RepositoryID, cfg.BaseRef,
		); err != nil {
			return onboardConfig{}, err
		}
	}
	return cfg, nil
}

// validateDaemonRecipePath refuses a -recipe path that lives under /dev (such
// as /dev/stdin or bash's /dev/fd/N process substitution, which would name the
// daemon's own descriptors) or is not a regular file (such as a FIFO, which
// would block the HTTP handler before host.Begin and never join on shutdown).
func validateDaemonRecipePath(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("onboard: resolve -recipe %q: %w", path, err)
	}
	if isUnderDev(abs) {
		return fmt.Errorf(
			"onboard: -recipe %q is under /dev and cannot be read reliably by the running daemon; "+
				"pass a regular file or use the stop-and-start procedure",
			path)
	}
	resolved, err := canonicalPath(abs)
	if err != nil {
		return fmt.Errorf("onboard: resolve -recipe %q: %w", path, err)
	}
	if isUnderDev(resolved) {
		return fmt.Errorf(
			"onboard: -recipe %q resolves under /dev and cannot be read reliably by the running daemon; "+
				"pass a regular file or use the stop-and-start procedure",
			path)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("onboard: read -recipe %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf(
			"onboard: -recipe %q is not a regular file; "+
				"pass a regular file or use the stop-and-start procedure",
			path)
	}
	return nil
}

func isUnderDev(path string) bool {
	clean := filepath.Clean(path)
	return clean == "/dev" || strings.HasPrefix(clean, "/dev/")
}

func matchDaemonDir(flagName, requested, daemonDir string) error {
	want, err := canonicalPath(daemonDir)
	if err != nil {
		return fmt.Errorf("onboard: resolve daemon %s: %w", flagName, err)
	}
	got, err := canonicalPath(requested)
	if err != nil {
		return fmt.Errorf("onboard: resolve %s %q: %w", flagName, requested, err)
	}
	if got != want {
		return fmt.Errorf(
			"onboard: %s %q does not match this running daemon's %q; "+
				"pass the daemon's directory or use the stop-and-start procedure",
			flagName, requested, daemonDir)
	}
	return nil
}

// canonicalPath resolves symlinks along the deepest existing prefix of path
// and rejoins any non-existent trailing segments, so symlinked roots (such as
// /var vs /private/var on macOS) match and non-existent paths still compare
// cleanly without failing on missing intermediate directories.
func canonicalPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	var tail []string
	cur := abs
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func matchDaemonTool(flagName, requested, daemonTool string) error {
	if requested == daemonTool && !strings.ContainsRune(requested, filepath.Separator) {
		return nil
	}
	want, err := resolveDaemonToolPath(daemonTool)
	if err != nil {
		return fmt.Errorf("onboard: resolve daemon %s %q: %w", flagName, daemonTool, err)
	}
	got, err := resolveDaemonToolPath(requested)
	if err != nil {
		return fmt.Errorf(
			"onboard: %s %q could not be resolved to match this daemon's %q (%w); "+
				"omit %s or use the stop-and-start procedure",
			flagName, requested, daemonTool, err, flagName)
	}
	if got != want {
		return fmt.Errorf(
			"onboard: %s %q does not match this running daemon's %q; "+
				"omit %s or use the stop-and-start procedure",
			flagName, requested, daemonTool, flagName)
	}
	return nil
}

func resolveDaemonToolPath(tool string) (string, error) {
	if tool == "" {
		return "", errors.New("empty tool path")
	}
	resolved := tool
	if !strings.ContainsRune(tool, filepath.Separator) {
		looked, err := exec.LookPath(tool)
		if err != nil {
			return "", err
		}
		resolved = looked
	}
	return canonicalDatabasePath(resolved)
}

// onboardWriteDeadline serializes write-deadline updates between
// context.AfterFunc and stream writes. Each stream write refreshes the write
// deadline (to onboardStreamWriteTimeout while running, and to grace once
// cmdCtx ends) so a slow reader keeps its stream and slow teardown delivers
// stderr and the final result frame, while a client that stops reading fails
// its blocked write instead of holding the onboarding slot, build gate, or
// daemon shutdown. AfterFunc bounds a write already blocked when cmdCtx ends.
// Holding mu across all updates prevents a late AfterFunc from overwriting a
// fresher post-cancel deadline or touching the response after handler return.
type onboardWriteDeadline struct {
	mu         sync.Mutex
	canceled   func() bool
	grace      time.Duration
	set        func(time.Time) error
	now        func() time.Time
	closed     bool
	cancelSet  bool
	postCancel bool
}

func newOnboardWriteDeadline(
	canceled func() bool,
	grace time.Duration,
	set func(time.Time) error,
	now func() time.Time,
) *onboardWriteDeadline {
	if grace <= 0 {
		grace = onboardCancelWriteGrace
	}
	if now == nil {
		now = time.Now
	}
	return &onboardWriteDeadline{
		canceled: canceled,
		grace:    grace,
		set:      set,
		now:      now,
	}
}

func (d *onboardWriteDeadline) onCancel() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.postCancel {
		return
	}
	d.cancelSet = true
	_ = d.set(d.now().Add(d.grace))
}

func (d *onboardWriteDeadline) beforeWrite() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	if d.canceled() || d.cancelSet {
		d.postCancel = true
		_ = d.set(d.now().Add(d.grace))
		return
	}
	_ = d.set(d.now().Add(onboardStreamWriteTimeout))
}

func (d *onboardWriteDeadline) close() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
}

type onboardStreamWriter struct {
	mu          sync.Mutex
	w           io.Writer
	flush       func() error
	beforeWrite func()
	cancel      context.CancelFunc
	writeErr    error
}

func (s *onboardStreamWriter) failLocked(err error) {
	s.writeErr = err
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *onboardStreamWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	if err := json.NewEncoder(s.w).Encode(onboardStreamEvent{Stderr: string(p)}); err != nil {
		s.failLocked(err)
		return 0, err
	}
	if s.flush != nil {
		if err := s.flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			s.failLocked(err)
			return 0, err
		}
	}
	return len(p), nil
}

func (s *onboardStreamWriter) writeResult(result commandOutput) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeErr != nil {
		return
	}
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	if err := json.NewEncoder(s.w).Encode(onboardStreamEvent{Result: &result}); err != nil {
		s.failLocked(err)
		return
	}
	if s.flush != nil {
		if err := s.flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			s.failLocked(err)
		}
	}
}

// daemonOnboardJanitor adapts the running daemon's installation janitor to
// onboardJanitor without starting a second janitor loop. When the served view
// does not yet allow a repository or satisfy a pending envelope, it requests a
// serialized, throttled pass from the daemon's janitor and checks again.
type daemonOnboardJanitor struct {
	ctx  context.Context
	host *daemoncompose.OnboardHost
}

func (j daemonOnboardJanitor) ActiveFor(registrationID int64) bool {
	return j.host.Janitor.ActiveFor(registrationID)
}

func (j daemonOnboardJanitor) AllowsRepository(registrationID, installationID, repositoryID int64) bool {
	return j.host.Janitor.AllowsRepository(registrationID, installationID, repositoryID)
}

func (j daemonOnboardJanitor) AwaitAllowsRepository(registrationID, installationID, repositoryID int64) bool {
	if j.host.Janitor.AwaitAllowsRepository(registrationID, installationID, repositoryID) {
		return true
	}
	if j.ctx.Err() != nil {
		return false
	}
	if err := j.host.RequestJanitorPass(j.ctx, installPollInterval); err != nil {
		return false
	}
	return j.host.Janitor.AwaitAllowsRepository(registrationID, installationID, repositoryID)
}

func (j daemonOnboardJanitor) AwaitPendingReady(envelope publish.PendingInstallationEnvelope) (int64, bool) {
	if id, ok := j.host.Janitor.AwaitPendingReady(envelope); ok {
		return id, true
	}
	if j.ctx.Err() != nil {
		return 0, false
	}
	if err := j.host.RequestJanitorPass(j.ctx, installPollInterval); err != nil {
		return 0, false
	}
	return j.host.Janitor.AwaitPendingReady(envelope)
}

func armDaemonInstallationPoll(
	ctx context.Context,
	host *daemoncompose.OnboardHost,
	registrationID, activeEpoch, durableIntentRevision int64,
	expiresAt time.Time,
) error {
	schedule, err := newInstallationPollSchedule(registrationID, activeEpoch, durableIntentRevision, expiresAt)
	if err != nil {
		return err
	}
	if err := host.ArmInstallationPoll(ctx, schedule, time.Now().UTC()); err != nil {
		return fmt.Errorf("arm installation poll: %w", err)
	}
	return nil
}

// awaitDaemonTrustedInstallation waits up to wait for ready to hold while a
// background goroutine requests serialized janitor passes: the first pass is
// throttled at installPollInterval so an already-granted installation resolves
// promptly, and later passes run no more often than
// onboardDaemonPassRetryInterval while ready keeps polling at its usual
// cadence. Keeping ready non-blocking guarantees wait bounds the call even
// when an in-flight janitor pass is blocked on slow GitHub calls.
func awaitDaemonTrustedInstallation(
	ctx context.Context,
	wait time.Duration,
	registrationID int64,
	stderr io.Writer,
	ready func() bool,
	faults func() []publish.JanitorRegistrationFault,
	requestPass func(context.Context, time.Duration) error,
) error {
	if wait <= 0 {
		return errors.New("-install-wait must be positive")
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- func() error {
			passInterval := installPollInterval
			for {
				if err := requestPass(waitCtx, passInterval); err != nil {
					if waitCtx.Err() != nil {
						return ctx.Err()
					}
					return err
				}
				passInterval = onboardDaemonPassRetryInterval
				timer := time.NewTimer(passInterval)
				select {
				case <-waitCtx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}
		}()
	}()
	if err := awaitTrustedInstallation(
		func() (bool, error) { return ready(), nil },
		faults, registrationID, wait, stderr, cancel, done,
	); err != nil {
		return err
	}
	cancel()
	return <-done
}

func newDaemonOnboardEnv(
	host *daemoncompose.OnboardHost, stdout, stderr io.Writer,
) onboardEnv {
	return onboardEnv{
		store:      host.Store,
		authority:  host.Authority,
		keystore:   host.Keystore,
		client:     host.Client,
		apiBase:    host.APIBase,
		remoteBase: host.RemoteBase,
		armPoll: func(ctx context.Context, registrationID, activeEpoch, durableIntentRevision int64, expiresAt time.Time) error {
			return armDaemonInstallationPoll(ctx, host, registrationID, activeEpoch, durableIntentRevision, expiresAt)
		},
		withTrusted: func(ctx context.Context, cfg onboardConfig, installationID int64, run func(onboardJanitor) error) error {
			ready := func() bool {
				return host.Janitor.AllowsRepository(cfg.RegistrationID, installationID, cfg.RepositoryID)
			}
			if err := awaitDaemonTrustedInstallation(
				ctx, cfg.InstallWait, cfg.RegistrationID, stderr,
				ready, host.Janitor.RegistrationFaults, host.RequestJanitorPass,
			); err != nil {
				return err
			}
			return run(daemonOnboardJanitor{ctx: ctx, host: host})
		},
		withPending: func(ctx context.Context, cfg onboardConfig, run func(onboardJanitor) error) error {
			started := time.Now().UTC()
			snapshot, err := host.Authority.InstallationAuthority(ctx, cfg.RegistrationID)
			if err != nil {
				return err
			}
			if snapshot.Pending == nil {
				return errors.New("pending installation intent disappeared")
			}
			if err := armDaemonInstallationPoll(ctx, host, cfg.RegistrationID,
				snapshot.Pending.ActiveEpoch, snapshot.Pending.DurableIntentRevision,
				snapshot.Pending.ExpiresAt); err != nil {
				return err
			}
			pending := *snapshot.Pending
			_, _ = fmt.Fprintf(stderr,
				"onboard: waiting for the installation grant until intent revision %d expires at %s\n",
				pending.DurableIntentRevision, pending.ExpiresAt.UTC().Format(time.RFC3339))
			passInterval := installPollInterval
			onArmed := func(checkCtx context.Context) error {
				if err := refuseRemovedInstallation(
					checkCtx, host.Authority, cfg.RegistrationID, pending.InstallationID, pending.ExpectedAccountID, started,
				); err != nil {
					return err
				}
				if err := host.RequestJanitorPass(checkCtx, passInterval); err != nil {
					return err
				}
				passInterval = onboardDaemonPassRetryInterval
				return refuseRemovedInstallation(
					checkCtx, host.Authority, cfg.RegistrationID, pending.InstallationID, pending.ExpectedAccountID, started,
				)
			}
			// Bound the wait to the pending envelope's expiry directly so a
			// stopped daemon scheduler loop cannot hold the onboarding slot
			// past intent expiry.
			waitCtx, cancelWait := context.WithDeadlineCause(ctx, pending.ExpiresAt, errInstallationPollExpired)
			defer cancelWait()
			err = awaitInstallationPollLoop(waitCtx, host.Store, installPollScheduleID(cfg.RegistrationID), nil, onArmed)
			if err != nil && ctx.Err() == nil &&
				errors.Is(context.Cause(waitCtx), errInstallationPollExpired) {
				err = errInstallationPollExpired
			}
			if err != nil {
				if errors.Is(err, errInstallationPollExpired) {
					return expiredWaitError(pending, cfg.RegistrationID,
						host.Janitor.ObservedInstallations(cfg.RegistrationID), host.Janitor.RegistrationFaults())
				}
				return err
			}
			return run(daemonOnboardJanitor{ctx: ctx, host: host})
		},
		newBuilder: func(_ onboardConfig, _ *store.Store, tokens publish.TokenSource, buildStderr io.Writer) (operations.ProjectImageBuilder, error) {
			return host.NewImageBuilder(tokens, buildStderr)
		},
		stdout: stdout,
		stderr: stderr,
	}
}

// runOnboardThroughDaemon forwards freesided onboard to the running daemon
// holding dbPath's lock. A daemon with no advertised control socket, an
// unreachable control socket (such as a stale .control.json while another
// command holds the lock), or no /onboard route falls back to the "stop the
// daemon first" refusal.
func runOnboardThroughDaemon(
	ctx context.Context, cfg onboardConfig, args []string, stdout, stderr io.Writer,
) error {
	stopFirst := func() error {
		return fmt.Errorf("onboard: stop the daemon first (%s.daemon.lock is held)", cfg.DBPath)
	}
	canonical, err := canonicalDatabasePath(cfg.DBPath)
	if err != nil {
		return err
	}
	client, err := newControlClient(canonical)
	if errors.Is(err, fs.ErrNotExist) {
		return stopFirst()
	}
	if err != nil {
		return fmt.Errorf("onboard: stop the daemon first (%s.daemon.lock is held; %w)", cfg.DBPath, err)
	}
	defer client.Close()

	absArgs, err := absolutizeOnboardArgs(args, client.dbPath)
	if err != nil {
		return err
	}
	err = callOnboardStream(ctx, client, absArgs, stdout, stderr)
	if errors.Is(err, errOnboardRouteUnavailable) {
		return stopFirst()
	}
	if errors.Is(err, errOnboardDialFailed) {
		return fmt.Errorf("onboard: stop the daemon first (%s.daemon.lock is held; %w)", cfg.DBPath, err)
	}
	return err
}

func callOnboardStream(
	ctx context.Context, client *controlClient, args []string, stdout, stderr io.Writer,
) error {
	body, err := json.Marshal(args)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(controlEnvelope{DBPath: client.dbPath, Payload: body})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon-control"+onboardRoute, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", errOnboardDialFailed, err)
	}
	defer response.Body.Close() //nolint:errcheck // response is complete before return
	if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusMethodNotAllowed {
		return errOnboardRouteUnavailable
	}
	if response.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		var remote controlError
		if err := strictjson.Decode(respBody, &remote, strictjson.RejectInvalidUTF8, 4096); err == nil && remote.Message != "" {
			return remoteControlError{message: remote.Message, cause: controlErrorCause(remote.Kind)}
		}
		return fmt.Errorf("daemon control refused request (HTTP %d): %s", response.StatusCode, bytes.TrimSpace(respBody))
	}
	reader := bufio.NewReader(response.Body)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var event onboardStreamEvent
			if err := strictjson.Decode(trimmed, &event, strictjson.RejectInvalidUTF8, 20<<20); err != nil {
				return fmt.Errorf("decode daemon onboarding stream: %w", err)
			}
			if event.Stderr != "" {
				if _, err := io.WriteString(stderr, event.Stderr); err != nil {
					return err
				}
			}
			if event.Result != nil {
				// Wait for the server's chunked EOF so its handler's defer
				// done() has released the single-command slot before a
				// back-to-back onboard invocation starts.
				_, _ = io.Copy(io.Discard, io.LimitReader(reader, 16))
				if _, err := io.WriteString(stdout, event.Result.Output); err != nil {
					return err
				}
				if event.Result.Error != "" {
					return remoteControlError{message: event.Result.Error, cause: controlErrorCause(event.Result.Kind)}
				}
				return nil
			}
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(readErr, io.EOF) {
				return errors.New("running daemon closed the onboarding stream before completing")
			}
			return fmt.Errorf("read daemon onboarding stream: %w", readErr)
		}
	}
}

// absolutizeOnboardArgs rewrites every host path flag in args to an absolute
// path before sending args to the daemon, whose working directory may differ
// from the caller's. -db is replaced with canonicalDB so the daemon's database
// path check matches in place without appending after a trailing positional
// repository name.
func absolutizeOnboardArgs(args []string, canonicalDB string) ([]string, error) {
	out := append([]string(nil), args...)
	start := 0
	if len(out) > 0 && !strings.HasPrefix(out[0], "-") {
		start = 1
	}
	boolFlags := map[string]bool{
		"resume":         true,
		"replace-intent": true,
		"no-image":       true,
	}
	pathFlags := map[string]bool{
		"state-dir":       true,
		"credentials-dir": true,
		"recipe":          true,
		"source":          true,
		"temp-dir":        true,
	}
	toolFlags := map[string]bool{
		"git":       true,
		"container": true,
	}
	transform := func(name, value string) (string, error) {
		if name == "db" {
			return canonicalDB, nil
		}
		if value == "" {
			return "", nil
		}
		if pathFlags[name] || (toolFlags[name] && strings.ContainsRune(value, filepath.Separator)) {
			abs, err := filepath.Abs(value)
			if err != nil {
				return "", fmt.Errorf("resolve -%s %q: %w", name, value, err)
			}
			return abs, nil
		}
		return value, nil
	}
	for i := start; i < len(out); i++ {
		arg := out[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") {
			break
		}
		trimmed := strings.TrimLeft(arg, "-")
		name, value, hasEq := strings.Cut(trimmed, "=")
		if hasEq {
			next, err := transform(name, value)
			if err != nil {
				return nil, err
			}
			if next != value {
				prefix := arg[:len(arg)-len(value)]
				out[i] = prefix + next
			}
			continue
		}
		if boolFlags[name] {
			continue
		}
		if i+1 >= len(out) {
			break
		}
		next, err := transform(name, out[i+1])
		if err != nil {
			return nil, err
		}
		out[i+1] = next
		i++
	}
	return out, nil
}
