package cordonhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// ClientConfig is a client's configuration.
type ClientConfig struct {
	// Socket is the launcher's Unix socket.
	Socket string
	// Build is the client's build; a launcher of any other is refused.
	Build string
	// Seeder is the daemon's own seeder. The client seeds each launch's
	// base with it, on the daemon's host, and streams the result.
	Seeder cordon.Seeder
	// Recorder keeps each conformance record the launcher's suite writes.
	Recorder cordon.ConformanceRecorder
	// ScratchRoot is a private directory the client owns: it seeds under
	// seeds/ and keeps a failed run's transcript and stderr under runs/.
	ScratchRoot string
	// ExportRoot is where the client receives each clean run's export, at
	// <ExportRoot>/<runID>/export. The stage driver accepts a cordoned
	// run's released export only at <CordonRunsRoot>/<runID>/export, so the
	// composition passes the driver's CordonRunsRoot here.
	ExportRoot string
}

// Hello is what a launcher says of itself before any request.
type Hello struct {
	Build string
	// Launcher is a name the launcher's process drew when it started. What
	// its suites declare lasts only as long as the process does.
	Launcher string
	// Configurations are the classes the launcher launches, the cordoned one
	// first, each with its configuration digest.
	Configurations []ClassConfiguration
	Account        Account
	// Facts is nil when the launcher could not read them, which refuses
	// every launch on it.
	Facts *cordon.HostFacts
	// MemoryPressure is the host's level when the launcher answered, nil
	// when it sent none. Either a level that isn't normal or none withholds
	// new launches from the host; it refuses nothing here.
	MemoryPressure *cordon.MemoryPressure
}

// ClassConfiguration is one class a launcher launches and the digest of the
// configuration it launches it under.
type ClassConfiguration struct {
	Class  domain.RunnerBackendClass
	Digest domain.Digest
}

// ConfigurationDigest is class's digest, empty when the launcher doesn't
// launch it.
func (h Hello) ConfigurationDigest(class domain.RunnerBackendClass) domain.Digest {
	for _, c := range h.Configurations {
		if c.Class == class {
			return c.Digest
		}
	}
	return ""
}

// Client is the backend seam over a launcher: it has *cordon.Backend's
// operations, and its suites' two passes (Suite), and each runs on the
// launcher over a connection of its own.
//
// Tier A: it sends a launch's token, once, after the hello, and receives
// the run's end report, which it checks before the gate reads it, and a
// clean run's export, which it receives as untrusted input (receipt.go).
type Client struct {
	cfg ClientConfig

	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	detached bool

	// starting counts the launches and checks that haven't returned.
	starting atomic.Int32
}

// NewClient checks cfg. It connects to nothing until an operation runs.
func NewClient(cfg ClientConfig) (*Client, error) {
	if cfg.Socket == "" || cfg.Build == "" || cfg.Seeder == nil || cfg.Recorder == nil ||
		!filepath.IsAbs(cfg.ScratchRoot) || !filepath.IsAbs(cfg.ExportRoot) {
		return nil, errors.New("cordonhost: a client needs a socket, a build, a seeder, a recorder, and absolute scratch and export roots")
	}
	return &Client{cfg: cfg, conns: map[net.Conn]struct{}{}}, nil
}

// clientConn is one operation's connection, past its hello.
type clientConn struct {
	c     *Client
	conn  net.Conn
	hello Hello
	// class is the one class whose records this operation keeps: the class
	// of its launch, check, or pass. Empty keeps none.
	class domain.RunnerBackendClass
	// writeMu keeps a launch's cancel frame out of the middle of its seed
	// stream and of a record's answer.
	writeMu sync.Mutex
}

func (cc *clientConn) write(f frame) error {
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	return writeFrame(cc.conn, f)
}

// dial connects and exchanges hellos: the client's build goes first, and
// nothing else crosses until the launcher's hello names the same build.
func (c *Client) dial(ctx context.Context) (*clientConn, error) {
	c.mu.Lock()
	detached := c.detached
	c.mu.Unlock()
	if detached {
		return nil, cordon.ErrDetached
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.cfg.Socket)
	if err != nil {
		return nil, fmt.Errorf("cordonhost: connect to the launcher: %w", err)
	}
	c.mu.Lock()
	if c.detached {
		c.mu.Unlock()
		_ = conn.Close()
		return nil, cordon.ErrDetached
	}
	c.conns[conn] = struct{}{}
	c.mu.Unlock()
	cc := &clientConn{c: c, conn: conn}
	// A launcher that accepts and never answers would hold the hello, and
	// the caller with it, for good: a forward accepts for its host whether
	// or not the launcher there answers. Ending ctx closes the connection.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	cc.hello, err = exchangeHellos(conn, c.cfg.Build)
	if !stop() {
		cc.close()
		return nil, ctx.Err()
	}
	if err != nil {
		cc.close()
		return nil, c.lost(err)
	}
	return cc, nil
}

// exchangeHellos sends a client's hello, its build alone, and reads the
// launcher's, which must name the same build and be well formed.
func exchangeHellos(conn net.Conn, build string) (Hello, error) {
	if err := writeFrame(conn, frame{Kind: kindHello, Hello: &helloBody{Build: build}}); err != nil {
		return Hello{}, err
	}
	f, err := readFrame(conn, true)
	if err != nil {
		return Hello{}, err
	}
	if f.Kind == kindReply {
		if f.Reply == nil || f.Reply.Error == nil {
			return Hello{}, fmt.Errorf("%w: a reply where the launcher's hello belongs", ErrProtocol)
		}
		return Hello{}, decodeError(f.Reply.Error, "")
	}
	h := f.Hello
	if h == nil {
		return Hello{}, fmt.Errorf("%w: a hello with no body", ErrProtocol)
	}
	if h.Build != build {
		return Hello{}, &BuildMismatchError{Launcher: boundText(h.Build), Client: build}
	}
	if !validConfigurations(h.Configurations) || h.Account == nil || h.Account.Name == "" || !shortText(h.Account.Name) {
		return Hello{}, fmt.Errorf("%w: a malformed launcher hello", ErrProtocol)
	}
	hello := Hello{Build: h.Build, Launcher: h.Launcher, Account: *h.Account}
	for _, c := range h.Configurations {
		hello.Configurations = append(hello.Configurations, ClassConfiguration{Class: c.RunnerClass, Digest: c.Digest})
	}
	if h.Facts != nil {
		hello.Facts = &cordon.HostFacts{
			ScreenRecording: h.Facts.ScreenRecording, Accessibility: h.Facts.Accessibility,
			DesktopSession: h.Facts.DesktopSession, Console: h.Facts.Console, Covered: h.Facts.Covered,
		}
	}
	if h.MemoryPressure != nil {
		level := cordon.MemoryPressure(*h.MemoryPressure)
		hello.MemoryPressure = &level
	}
	return hello, nil
}

// validConfigurations accepts a hello's list of classes: the cordoned one
// first, each under the cordon, named once, and with a digest.
func validConfigurations(list []configurationBody) bool {
	if len(list) == 0 || list[0].RunnerClass != domain.BackendCordonedHostProcess {
		return false
	}
	for i, c := range list {
		if !c.RunnerClass.RunsUnderCordon() || !contentaddr.Valid(string(c.Digest)) ||
			slices.ContainsFunc(list[:i], func(o configurationBody) bool { return o.RunnerClass == c.RunnerClass }) {
			return false
		}
	}
	return true
}

func (cc *clientConn) close() {
	cc.c.mu.Lock()
	delete(cc.c.conns, cc.conn)
	cc.c.mu.Unlock()
	_ = cc.conn.Close()
}

// lost is the error for a connection that failed: ErrDetached once the
// client detached, err otherwise.
func (c *Client) lost(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.detached {
		return fmt.Errorf("%w: %w", cordon.ErrDetached, err)
	}
	return err
}

// await reads the launcher's frames until its reply, keeping each record
// its suite sends on the way.
func (cc *clientConn) await(ctx context.Context) (*replyBody, error) {
	for {
		f, err := readFrame(cc.conn, false)
		if err != nil {
			return nil, err
		}
		switch f.Kind {
		case kindReply:
			return f.Reply, nil
		case kindRecord:
			answer := recordedBody{}
			if err := cc.keep(ctx, f.Record); err != nil {
				answer.Error = boundText(err.Error())
			}
			if err := cc.write(frame{Kind: kindRecorded, Recorded: &answer}); err != nil {
				return nil, err
			}
		case kindHello, kindLaunch, kindCheck, kindCancel, kindRecorded, kindStarted, kindRequestCancellation,
			kindRecover, kindRecoverCheck, kindReleaseFinished, kindExport, kindFull, kindProbeBeforeJob, kindDeviceHold,
			kindLeftovers, kindMessage, kindReadTranscript:
			return nil, fmt.Errorf("%w: the launcher sent a %s frame", ErrProtocol, f.Kind)
		}
	}
}

// keep validates a record the launcher's suite wrote and hands it to the
// client's recorder. It must be for the class the operation asked for,
// bound to the digest this connection's hello named for that class, so a
// pass of one class never proves another.
func (cc *clientConn) keep(ctx context.Context, body *recordBody) error {
	record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: body.Backend, Outcome: body.Outcome, ConfigurationDigest: body.ConfigurationDigest,
		Capabilities: body.Capabilities, ProvedAt: body.ProvedAt,
	})
	if err != nil {
		return fmt.Errorf("the launcher's record: %w", err)
	}
	if cc.class == "" || record.Backend != cc.class {
		return fmt.Errorf("the launcher's record is for %s, but the operation is for %q", record.Backend, cc.class)
	}
	if digest := cc.hello.ConfigurationDigest(cc.class); digest == "" || record.ConfigurationDigest != digest {
		return fmt.Errorf("the launcher's record is bound to %s, not the %q its hello named", record.ConfigurationDigest, digest)
	}
	return cc.c.cfg.Recorder.RecordBackendConformance(context.WithoutCancel(ctx), record)
}

// call runs one request that isn't a launch: the connection closes when
// ctx ends, which ends the operation on the launcher.
func (c *Client) call(ctx context.Context, req frame) (*replyBody, error) {
	return c.callThen(ctx, req, nil)
}

// callThen is call with then run on the reply before the connection
// closes, to read a stream that follows it.
func (c *Client) callThen(ctx context.Context, req frame, then func(io.Reader, *replyBody) error) (*replyBody, error) {
	cc, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer cc.close()
	cc.class = req.RunnerClass
	stop := context.AfterFunc(ctx, func() { _ = cc.conn.Close() })
	defer stop()
	if err := cc.write(req); err != nil {
		return nil, c.ended(ctx, err)
	}
	reply, err := cc.await(ctx)
	if err != nil {
		return nil, c.ended(ctx, err)
	}
	if then != nil {
		if err := then(cc.conn, reply); err != nil {
			return nil, c.ended(ctx, err)
		}
	}
	return reply, nil
}

func (c *Client) ended(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return c.lost(err)
}

// expectEmpty checks a reply that carries only a possible refusal.
func expectEmpty(reply *replyBody, runID string) error {
	if reply.Error != nil {
		return decodeError(reply.Error, runID)
	}
	if reply.End != nil || reply.CheckEnd != nil || reply.Started != nil || reply.Export != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil {
		return fmt.Errorf("%w: an answer where none belongs", ErrProtocol)
	}
	return nil
}

// Hello connects and returns the launcher's hello.
func (c *Client) Hello(ctx context.Context) (Hello, error) {
	cc, err := c.dial(ctx)
	if err != nil {
		return Hello{}, err
	}
	cc.close()
	return cc.hello, nil
}

// Launch runs req on the launcher. The client seeds req's base with its
// own seeder, sends the request with its token, and streams the seed. As
// with the backend, canceling ctx cancels the run for good; a connection
// that closes mid-launch returns an error wrapping cordon.ErrDetached and
// leaves the run running, for Recover to adopt.
func (c *Client) Launch(ctx context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.LaunchResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if req.Seeder != nil {
		return cordon.LaunchResult{}, errors.New("cordonhost: a launch on a host seeds from the client's seeder")
	}
	// The wire omits the cordoned class, so a missing one is refused here
	// rather than sent as the cordoned class.
	if !req.Class.RunsUnderCordon() {
		return cordon.LaunchResult{}, fmt.Errorf("cordonhost: runner class %q doesn't run under the cordon", req.Class)
	}
	reply, err := c.start(ctx, req.Class, nil, req.RunID, req.Repository, req.BaseRef, req.BaseSHA, func(cc *clientConn, seed string) error {
		// The token's one crossing, cleared once written.
		token := req.Token.Reveal()
		defer clear(token)
		return cc.send(frame{Kind: kindLaunch, Launch: &launchBody{
			RunnerClass: wireClass(req.Class), RunID: req.RunID, Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA,
			Prompt: req.Prompt, Args: req.Args, Token: token, RequireProof: req.RequireProof,
		}}, seed)
	})
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	end, err := checkEnd(reply, false)
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	res := cordon.LaunchResult{ExitCode: end.ExitCode, EndedBy: end.EndedBy}
	res.TranscriptPath, res.StderrPath, err = c.keepFailure(req.RunID, end)
	return res, err
}

// Check runs req on the launcher as Launch runs a launch: the client seeds
// req's base with req.Seeder when one is set, and its own seeder otherwise,
// and streams it. A check's tree need not be on the forge: a cordoned
// self-check seeds the commit an import produced, which reaches the forge
// only at publication (#3627). Canceling ctx cancels the
// run for good, and a connection that closes mid-check returns an error
// wrapping cordon.ErrDetached and leaves the run running, for RecoverCheck
// to adopt. req.MaxOutputBytes is at most MaxCheckOutputBytes, the most
// one reply carries. The result's Output is the command's own bytes, so it
// is untrusted.
func (c *Client) Check(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.CheckResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if err := checkOutputBound(req.MaxOutputBytes); err != nil {
		return cordon.CheckResult{}, err
	}
	// As for a launch, a missing class is refused rather than sent as the
	// cordoned one.
	if !req.Class.RunsUnderCordon() {
		return cordon.CheckResult{}, fmt.Errorf("cordonhost: runner class %q doesn't run under the cordon", req.Class)
	}
	reply, err := c.start(ctx, req.Class, req.Seeder, req.RunID, req.Repository, req.BaseRef, req.BaseSHA, func(cc *clientConn, seed string) error {
		return cc.send(frame{Kind: kindCheck, Check: &checkBody{
			RunnerClass: wireClass(req.Class), RunID: req.RunID, Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA,
			Argv: req.Argv, MaxOutputBytes: req.MaxOutputBytes, RequireProof: req.RequireProof,
		}}, seed)
	})
	if err != nil {
		return cordon.CheckResult{}, err
	}
	return checkResult(reply, false, req.MaxOutputBytes)
}

// start runs an operation that starts a run, a launch or a check: it seeds
// the base with seeder, or the client's own when seeder is nil, writes the
// request and the seed
// through send, and reads the launcher's reply, returning its refusal as
// the backend's error. The launcher cancels the run only on the cancel
// frame ctx's end sends; a connection that closes before the reply leaves
// the run running.
func (c *Client) start(
	ctx context.Context, class domain.RunnerBackendClass, seeder cordon.Seeder, runID, repository, baseRef, baseSHA string,
	send func(*clientConn, string) error,
) (*replyBody, error) {
	c.starting.Add(1)
	defer c.starting.Add(-1)
	cc, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer cc.close()
	cc.class = class
	seed, err := c.seed(ctx, seeder, runID, repository, baseRef, baseSHA)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(seed) }()
	// The launcher cancels the run only on this frame, never on a
	// connection that closes; a detached client sends nothing.
	stop := context.AfterFunc(ctx, func() {
		c.mu.Lock()
		detached := c.detached
		c.mu.Unlock()
		if !detached {
			_ = cc.write(frame{Kind: kindCancel})
		}
	})
	defer stop()
	err = send(cc, seed)
	if err != nil {
		// End the stream, so a launcher still reading the seed sees it
		// end short and refuses instead of waiting for more.
		cc.closeWrite()
	}
	// A launcher that refused before it read the whole seed has replied;
	// its reply says why.
	reply, readErr := cc.await(ctx)
	if readErr != nil {
		if err != nil {
			return nil, c.lost(err)
		}
		return nil, c.launchLost(readErr)
	}
	if reply.Error != nil {
		return nil, decodeError(reply.Error, runID)
	}
	if err != nil {
		return nil, c.lost(err)
	}
	return reply, nil
}

// send writes a request frame and the seed stream after it, together
// under the write lock, so a cancel frame can't land inside the seed.
func (cc *clientConn) send(f frame, seed string) error {
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	if err := writeFrame(cc.conn, f); err != nil {
		return err
	}
	return writeTree(cc.conn, seed)
}

// closeWrite ends what the client sends on the connection, or closes it
// where that can't be done alone.
func (cc *clientConn) closeWrite() {
	if w, ok := cc.conn.(interface{ CloseWrite() error }); ok && w.CloseWrite() == nil {
		return
	}
	_ = cc.conn.Close()
}

// launchLost is a launch's connection closing before its reply: the run
// keeps running under its supervisor, as a detached backend's does.
func (c *Client) launchLost(err error) error {
	return fmt.Errorf("%w: the launcher's connection closed mid-launch; the run keeps running: %w", cordon.ErrDetached, err)
}

// seed fills the client's seed directory for runID with seeder, or the
// daemon's own when seeder is nil, removing what an earlier attempt at the
// same run left.
func (c *Client) seed(ctx context.Context, seeder cordon.Seeder, runID, repository, baseRef, baseSHA string) (string, error) {
	seeds := filepath.Join(c.cfg.ScratchRoot, "seeds")
	if err := os.MkdirAll(seeds, 0o700); err != nil {
		return "", fmt.Errorf("cordonhost: seed directory: %w", err)
	}
	dir := filepath.Join(seeds, runID)
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("cordonhost: remove an earlier seed: %w", err)
	}
	if seeder == nil {
		seeder = c.cfg.Seeder
	}
	if err := seeder.FetchBaseWorktree(ctx, repository, baseRef, baseSHA, dir); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("cordonhost: seed %s: %w", runID, err)
	}
	return dir, nil
}

// checkEnd checks a launcher's report of how a run ended before anything
// reads it: a known end with a plausible exit status, a launch's never
// lost, an export only with a recovery's clean, exported end, and a
// failure's transcript only with a failed end, within its bound.
func checkEnd(reply *replyBody, recovery bool) (*endBody, error) {
	end := reply.End
	if end == nil || reply.CheckEnd != nil || reply.Started != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil {
		return nil, fmt.Errorf("%w: a reply with no end", ErrProtocol)
	}
	if !slices.Contains(cordon.AllEndedBy, end.EndedBy) || end.ExitCode < -1 || end.ExitCode > 255 || !shortText(end.Reason) {
		return nil, fmt.Errorf("%w: an end of %q with exit status %d", ErrProtocol, end.EndedBy, end.ExitCode)
	}
	switch {
	case recovery && !slices.Contains(cordon.AllRecoveryOutcomes, end.Outcome):
		return nil, fmt.Errorf("%w: a recovery outcome of %q", ErrProtocol, end.Outcome)
	case !recovery && (end.Outcome != "" || end.EndedBy == cordon.EndedByLost):
		return nil, fmt.Errorf("%w: a launch that ended %q with outcome %q", ErrProtocol, end.EndedBy, end.Outcome)
	}
	exported := recovery && end.Outcome == cordon.RecoveryExported
	if exported != (reply.Export != nil) || (exported && (end.EndedBy != cordon.EndedByExited || end.ExitCode != 0)) {
		return nil, fmt.Errorf("%w: an export with an end of %q, exit status %d, outcome %q", ErrProtocol, end.EndedBy, end.ExitCode, end.Outcome)
	}
	failed := end.EndedBy == cordon.EndedByStalled || (end.EndedBy == cordon.EndedByExited && end.ExitCode != 0)
	if recovery && end.Outcome == cordon.RecoveryFailed && !failed {
		return nil, fmt.Errorf("%w: a failed recovery that ended %q with exit status %d", ErrProtocol, end.EndedBy, end.ExitCode)
	}
	carries := end.Transcript != nil || end.Stderr != nil
	if carries && (!failed || (recovery && end.Outcome != cordon.RecoveryFailed)) {
		return nil, fmt.Errorf("%w: a transcript with an end that did not fail", ErrProtocol)
	}
	for _, body := range []*failureBody{end.Transcript, end.Stderr} {
		if body != nil && len(body.Bytes) > ward.MaxFailureTranscriptBytes {
			return nil, fmt.Errorf("%w: a transcript over %d bytes", ErrProtocol, ward.MaxFailureTranscriptBytes)
		}
	}
	return end, nil
}

// checkResult checks a launcher's report of how a check ended before
// anything reads it, as checkEnd checks a launch's: a known end with a
// plausible exit status, a check's never lost, a reason with a lost end
// alone, and output within the bound the request set.
func checkResult(reply *replyBody, recovery bool, maxBytes int64) (cordon.CheckResult, error) {
	end := reply.CheckEnd
	if end == nil || reply.End != nil || reply.Started != nil || reply.Export != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil {
		return cordon.CheckResult{}, fmt.Errorf("%w: a reply with no check end", ErrProtocol)
	}
	if !slices.Contains(cordon.AllEndedBy, end.EndedBy) || end.ExitCode < -1 || end.ExitCode > 255 || !shortText(end.Reason) {
		return cordon.CheckResult{}, fmt.Errorf("%w: a check end of %q with exit status %d", ErrProtocol, end.EndedBy, end.ExitCode)
	}
	lost := end.EndedBy == cordon.EndedByLost
	switch {
	case lost && !recovery:
		return cordon.CheckResult{}, fmt.Errorf("%w: a check that ended lost", ErrProtocol)
	case lost != (end.Reason != ""):
		return cordon.CheckResult{}, fmt.Errorf("%w: a check end of %q with reason %q", ErrProtocol, end.EndedBy, end.Reason)
	case int64(len(end.Output)) > maxBytes:
		return cordon.CheckResult{}, fmt.Errorf("%w: %d bytes of output over the %d asked for", ErrProtocol, len(end.Output), maxBytes)
	}
	return cordon.CheckResult{
		ExitCode: end.ExitCode, EndedBy: end.EndedBy, Output: end.Output, Truncated: end.Truncated, Reason: end.Reason,
	}, nil
}

// keepFailure writes a failed end's transcript and stderr under
// runs/<runID> in the scratch root and returns their paths, as a local
// launch's result names its own. A body the launcher didn't send leaves
// its file absent, which the gate reads as unavailable. An end that did
// not fail names no paths.
func (c *Client) keepFailure(runID string, end *endBody) (string, string, error) {
	failed := end.EndedBy == cordon.EndedByStalled || (end.EndedBy == cordon.EndedByExited && end.ExitCode != 0)
	if !failed || end.Outcome == cordon.RecoveryCanceled || end.Outcome == cordon.RecoveryLost {
		return "", "", nil
	}
	dir := filepath.Join(c.cfg.ScratchRoot, "runs", runID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", fmt.Errorf("cordonhost: keep %s's transcript: %w", runID, err)
	}
	paths := [2]string{filepath.Join(dir, "transcript"), filepath.Join(dir, "stderr")}
	for i, body := range []*failureBody{end.Transcript, end.Stderr} {
		if err := keepFile(paths[i], body); err != nil {
			return "", "", fmt.Errorf("cordonhost: keep %s's transcript: %w", runID, err)
		}
	}
	return paths[0], paths[1], nil
}

func keepFile(path string, body *failureBody) error {
	if body == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".keep-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(body.Bytes)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// Export returns runID's export, received from the launcher into the
// client's export root as untrusted input (receipt.go). An export the
// client already received is returned from its receipt without a
// connection; a receipt cut short is removed and the launcher asked again.
// The launcher's refusals return as the backend's own errors.
func (c *Client) Export(ctx context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.ExportResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if res, ok, err := c.received(req.RunID); err != nil || ok {
		return res, err
	}
	_, res, err := c.fetch(ctx, frame{Kind: kindExport, Export: exportRequestOf(req)}, req.RunID, func(reply *replyBody) error {
		if reply.Error != nil {
			return decodeError(reply.Error, req.RunID)
		}
		if reply.End != nil || reply.Started != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil || reply.Export == nil {
			return fmt.Errorf("%w: an export reply with no export", ErrProtocol)
		}
		return nil
	})
	if err != nil {
		return cordon.ExportResult{}, err
	}
	return *res, nil
}

func exportRequestOf(req cordon.ExportRequest) *exportRequestBody {
	return &exportRequestBody{RunID: req.RunID, Transcript: req.Transcript, Sources: req.Sources}
}

// AuthenticateReleasedExport accepts dir only as runID's export in the
// client's export root, its members matching the receipt record the client
// wrote when it received them. It asks the launcher nothing.
func (c *Client) AuthenticateReleasedExport(ctx context.Context, runID, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !cordon.ValidRunID(runID) {
		return fmt.Errorf("%w: run id %q is not one plain path component", cordon.ErrExportUnauthenticated, runID)
	}
	l := c.receipt(runID)
	if dir != l.export {
		return fmt.Errorf("%w: %s is not %s's export directory", cordon.ErrExportUnauthenticated, dir, runID)
	}
	rec, err := readReceiptRecord(l.record, runID)
	if err != nil {
		return fmt.Errorf("%w: %w", cordon.ErrExportUnauthenticated, err)
	}
	return cordon.VerifyExportDigests(dir, rec.digests())
}

// Started reports whether runID's directory exists on the launcher.
func (c *Client) Started(ctx context.Context, runID string) (bool, error) {
	if !cordon.ValidRunID(runID) {
		return false, fmt.Errorf("cordonhost: run id %q is not one plain path component", runID)
	}
	reply, err := c.call(ctx, frame{Kind: kindStarted, RunID: runID})
	if err != nil {
		return false, err
	}
	if reply.Error != nil {
		return false, decodeError(reply.Error, runID)
	}
	if reply.Started == nil || reply.End != nil || reply.CheckEnd != nil || reply.Export != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil {
		return false, fmt.Errorf("%w: a Started reply with no answer", ErrProtocol)
	}
	return *reply.Started, nil
}

// DeviceHold returns what holds runID's end on the launcher, or nil when
// nothing does. What the launcher says is checked, since a notice shows it.
func (c *Client) DeviceHold(ctx context.Context, runID string) (*cordon.DeviceHold, error) {
	if !cordon.ValidRunID(runID) {
		return nil, fmt.Errorf("cordonhost: run id %q is not one plain path component", runID)
	}
	reply, err := c.call(ctx, frame{Kind: kindDeviceHold, RunID: runID})
	if err != nil {
		return nil, err
	}
	if reply.Error != nil {
		return nil, decodeError(reply.Error, runID)
	}
	body := reply.DeviceHold
	if body == nil || reply.End != nil || reply.CheckEnd != nil || reply.Started != nil || reply.Export != nil || reply.Leftovers != nil || reply.LiveTranscript != nil {
		return nil, fmt.Errorf("%w: a device hold reply with no answer", ErrProtocol)
	}
	if body.Reason == "" && len(body.Devices) == 0 {
		return nil, nil
	}
	hold := cordon.DeviceHold{Reason: body.Reason, Devices: body.Devices}
	if !hold.Valid() {
		return nil, fmt.Errorf("%w: a malformed device hold", ErrProtocol)
	}
	return &hold, nil
}

// ReadLiveTranscript returns up to maxBytes of runID's running writer's
// transcript from offset, for the daemon's live view. The bytes are the
// agent's own, untrusted and unscanned; the stage driver's tailer scans
// them before any leave the daemon. A reply longer than asked for is
// refused, so a launcher can't make the daemon hold more than it pulls.
func (c *Client) ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error) {
	if err := liveTranscriptRead(runID, offset, maxBytes); err != nil {
		return nil, err
	}
	req := &transcriptReadBody{RunID: runID, Offset: offset, MaxBytes: maxBytes}
	reply, err := c.call(ctx, frame{Kind: kindReadTranscript, ReadTranscript: req})
	if err != nil {
		return nil, err
	}
	if reply.Error != nil {
		return nil, decodeError(reply.Error, runID)
	}
	body := reply.LiveTranscript
	if body == nil || reply.End != nil || reply.CheckEnd != nil || reply.Started != nil || reply.Export != nil ||
		reply.DeviceHold != nil || reply.Leftovers != nil {
		return nil, fmt.Errorf("%w: a live transcript reply with no answer", ErrProtocol)
	}
	if len(body.Bytes) > maxBytes {
		return nil, fmt.Errorf("%w: a live transcript reply of %d bytes, past the %d asked for", ErrProtocol, len(body.Bytes), maxBytes)
	}
	return body.Bytes, nil
}

// Leftovers is what is left on the launcher's host. What the launcher says
// is checked, since a lost host gets launches again on an empty answer.
func (c *Client) Leftovers(ctx context.Context) (cordon.Leftovers, error) {
	reply, err := c.call(ctx, frame{Kind: kindLeftovers})
	if err != nil {
		return cordon.Leftovers{}, err
	}
	return leftoversOf(reply)
}

// leftoversOf is what a leftovers reply says, refused unless it's whole.
func leftoversOf(reply *replyBody) (cordon.Leftovers, error) {
	if reply.Error != nil {
		return cordon.Leftovers{}, decodeError(reply.Error, "")
	}
	body := reply.Leftovers
	if body == nil || reply.End != nil || reply.CheckEnd != nil || reply.Started != nil || reply.Export != nil || reply.DeviceHold != nil || reply.LiveTranscript != nil {
		return cordon.Leftovers{}, fmt.Errorf("%w: a leftovers reply with no answer", ErrProtocol)
	}
	left := cordon.Leftovers{Complete: body.Complete, Runs: body.Runs, Marked: body.Marked, Running: body.Running}
	if body.Runs == nil || body.Marked == nil || body.Running == nil || !left.Valid() {
		return cordon.Leftovers{}, fmt.Errorf("%w: a malformed leftovers reply", ErrProtocol)
	}
	return left, nil
}

// Starting reports whether any launch or check of this client hasn't
// returned: one the daemon gave up waiting for may still be on its way to
// the launcher.
func (c *Client) Starting() bool { return c.starting.Load() > 0 }

// RequestCancellation makes runID end canceled and never export.
func (c *Client) RequestCancellation(ctx context.Context, runID string) error {
	if !cordon.ValidRunID(runID) {
		return fmt.Errorf("cordonhost: run id %q is not one plain path component", runID)
	}
	reply, err := c.call(ctx, frame{Kind: kindRequestCancellation, RunID: runID})
	if err != nil {
		return err
	}
	return expectEmpty(reply, runID)
}

// Recover finds how runID ended on the launcher, waiting while it runs.
// Canceling ctx stops the wait and leaves the run running. A run that
// exited cleanly returns its export, received as Export receives it, and
// an export the client already received returns from its receipt without
// a connection.
func (c *Client) Recover(ctx context.Context, req cordon.RecoverRequest) (cordon.RecoveryResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.RecoveryResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if req.Export.RunID != req.RunID {
		return cordon.RecoveryResult{}, fmt.Errorf("cordonhost: recovering %s with %s's export", req.RunID, req.Export.RunID)
	}
	kept, ok, err := c.received(req.RunID)
	if err != nil {
		return cordon.RecoveryResult{}, err
	}
	if ok {
		return cordon.RecoveryResult{Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited, Export: kept}, nil
	}
	var end *endBody
	_, exp, err := c.fetch(ctx, frame{Kind: kindRecover, Recover: exportRequestOf(req.Export)}, req.RunID, func(reply *replyBody) error {
		if reply.Error != nil {
			return decodeError(reply.Error, req.RunID)
		}
		var err error
		end, err = checkEnd(reply, true)
		return err
	})
	if err != nil {
		return cordon.RecoveryResult{}, err
	}
	res := cordon.RecoveryResult{Outcome: end.Outcome, EndedBy: end.EndedBy, ExitCode: end.ExitCode, Reason: end.Reason}
	if exp != nil {
		res.Export = *exp
	}
	res.TranscriptPath, res.StderrPath, err = c.keepFailure(req.RunID, end)
	return res, err
}

// RecoverCheck finds how a check ended on the launcher, waiting while it
// runs, as the backend's RecoverCheck does: it never exports, and
// canceling ctx stops the wait and leaves the run running.
// req.MaxOutputBytes is at most MaxCheckOutputBytes.
func (c *Client) RecoverCheck(ctx context.Context, req cordon.CheckRecoverRequest) (cordon.CheckResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.CheckResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if err := checkOutputBound(req.MaxOutputBytes); err != nil {
		return cordon.CheckResult{}, err
	}
	reply, err := c.call(ctx, frame{Kind: kindRecoverCheck, RecoverCheck: &recoverCheckBody{
		RunID: req.RunID, MaxOutputBytes: req.MaxOutputBytes,
	}})
	if err != nil {
		return cordon.CheckResult{}, err
	}
	if reply.Error != nil {
		return cordon.CheckResult{}, decodeError(reply.Error, req.RunID)
	}
	return checkResult(reply, true, req.MaxOutputBytes)
}

// ReleaseFinished releases runIDs on the launcher, which removes each
// finished run's directory, and then the transcripts and exports the
// client kept for them.
func (c *Client) ReleaseFinished(ctx context.Context, runIDs []string) error {
	if len(runIDs) == 0 {
		return nil
	}
	for _, id := range runIDs {
		if !cordon.ValidRunID(id) {
			return fmt.Errorf("cordonhost: run id %q is not one plain path component", id)
		}
	}
	reply, err := c.call(ctx, frame{Kind: kindReleaseFinished, RunIDs: runIDs})
	if err != nil {
		return err
	}
	if err := expectEmpty(reply, ""); err != nil {
		return err
	}
	var errs []error
	for _, id := range runIDs {
		errs = append(errs, os.RemoveAll(filepath.Join(c.cfg.ScratchRoot, "runs", id)), c.receipt(id).release())
	}
	return errors.Join(errs...)
}

// ClassSuite is the launcher's suite for one class.
type ClassSuite struct {
	client *Client
	class  domain.RunnerBackendClass
}

// Suite is the launcher's suite for class. The launcher refuses a class it
// doesn't hold.
func (c *Client) Suite(class domain.RunnerBackendClass) ClassSuite {
	return ClassSuite{client: c, class: class}
}

// Full runs the class's whole conformance suite; its records reach the
// client's recorder on the way.
func (s ClassSuite) Full(ctx context.Context) error { return s.run(ctx, kindFull) }

// ProbeBeforeJob runs the class's pre-job probe.
func (s ClassSuite) ProbeBeforeJob(ctx context.Context) error { return s.run(ctx, kindProbeBeforeJob) }

func (s ClassSuite) run(ctx context.Context, k kind) error {
	reply, err := s.client.call(ctx, frame{Kind: k, RunnerClass: s.class})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	return expectEmpty(reply, "")
}

// SendMessage offers text to runID's agent as message ordinal, as
// cordon.Backend.SendMessage does, and returns once the launcher's backend
// took the message or refused it. A refusal wraps the backend's own
// sentinel. A connection that ends before the reply returns an error that
// wraps none of them, so the daemon leaves the message recorded and offers
// it again: the launcher's backend sees its context end and leaves a
// waiting message waiting.
//
// A message the backend would refuse for its shape is refused here, without
// dialing. Text that isn't valid UTF-8 is among them: JSON would cross it
// with each bad byte replaced, and the agent would read other words than
// the operator's. No error names the text.
func (c *Client) SendMessage(ctx context.Context, runID string, ordinal int64, commandID, text string) error {
	if err := messageShape(runID, ordinal, commandID, text); err != nil {
		return err
	}
	reply, err := c.call(ctx, frame{Kind: kindMessage, Message: &messageBody{
		RunID: runID, Ordinal: ordinal, CommandID: commandID, Text: text,
	}})
	if err != nil {
		return err
	}
	return expectEmpty(reply, runID)
}

// messageShape refuses a message the backend would refuse whatever its
// run's state, or a command ID over the daemon's own bound. Its errors
// wrap no cordon sentinel and never name the text.
func messageShape(runID string, ordinal int64, commandID, text string) error {
	switch {
	case !cordon.ValidRunID(runID):
		return fmt.Errorf("cordonhost: run id %q is not one plain path component", runID)
	case ordinal < 1:
		return fmt.Errorf("cordonhost: message %d needs a positive ordinal", ordinal)
	case commandID == "" || len(commandID) > domain.MaxOperatorMessageCommandIDBytes:
		return fmt.Errorf("cordonhost: message %d needs a command id of 1 to %d bytes", ordinal, domain.MaxOperatorMessageCommandIDBytes)
	case text == "" || len(text) > cordon.MaxMessageBytes || !utf8.ValidString(text):
		return fmt.Errorf("cordonhost: message %d must be UTF-8 text of 1 to %d bytes", ordinal, cordon.MaxMessageBytes)
	}
	return nil
}

// Detach closes every connection and refuses every later operation with
// cordon.ErrDetached, signaling nothing: the launches keep running on the
// launcher, for a later client to recover.
func (c *Client) Detach() {
	c.mu.Lock()
	c.detached = true
	conns := make([]net.Conn, 0, len(c.conns))
	for conn := range c.conns {
		conns = append(conns, conn)
	}
	c.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}
