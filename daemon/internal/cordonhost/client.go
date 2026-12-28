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
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type ClientConfig struct {
	Socket        string
	LauncherBuild string
	Seeder        cordon.Seeder
	Recorder      cordon.ConformanceRecorder
	ScratchRoot   string
	ExportRoot    string
}

type Hello struct {
	maintenanceVersion int
	maintenanceHost    domain.ExecutionHostID
	challenge          string
	LauncherBuild      string
	Launcher           string
	Configurations     []ClassConfiguration
	Account            Account
	Facts              *cordon.HostFacts
	MemoryPressure     *cordon.MemoryPressure
}

type ClassConfiguration struct {
	Class  domain.RunnerBackendClass
	Digest domain.Digest
}

func (h Hello) ConfigurationDigest(class domain.RunnerBackendClass) domain.Digest {
	for _, c := range h.Configurations {
		if c.Class == class {
			return c.Digest
		}
	}
	return ""
}

type Client struct {
	cfg ClientConfig

	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	detached bool

	starting atomic.Int32
}

func NewClient(cfg ClientConfig) (*Client, error) {
	if cfg.Socket == "" || cfg.LauncherBuild == "" || cfg.Seeder == nil || cfg.Recorder == nil ||
		!filepath.IsAbs(cfg.ScratchRoot) || !filepath.IsAbs(cfg.ExportRoot) {
		return nil, errors.New("cordonhost: a client needs a socket, a launcher build, a seeder, a recorder, and absolute scratch and export roots")
	}
	return &Client{cfg: cfg, conns: map[net.Conn]struct{}{}}, nil
}

type clientConn struct {
	c       *Client
	conn    net.Conn
	hello   Hello
	class   domain.RunnerBackendClass
	writeMu sync.Mutex
}

func (cc *clientConn) write(f frame) error {
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	return writeFrame(cc.conn, f)
}

func (c *Client) dial(ctx context.Context) (*clientConn, error) {
	return c.dialVersion(ctx, 0)
}

func (c *Client) dialVersion(ctx context.Context, version int) (*clientConn, error) {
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
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	cc.hello, err = exchangeVersion(conn, c.cfg.LauncherBuild, version)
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

func exchangeHellos(conn net.Conn, launcherBuild string) (Hello, error) {
	return exchangeVersion(conn, launcherBuild, 0)
}

func exchangeVersion(conn net.Conn, launcherBuild string, version int) (Hello, error) {
	if err := writeFrame(conn, frame{Kind: kindHello, Hello: &helloBody{LauncherBuild: launcherBuild, MaintenanceVersion: version}}); err != nil {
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
	if h.LauncherBuild != launcherBuild {
		return Hello{}, &BuildMismatchError{Launcher: boundText(h.LauncherBuild), Client: launcherBuild}
	}
	if !validConfigurations(h.Configurations) || h.Account == nil || h.Account.Name == "" || !shortText(h.Account.Name) {
		return Hello{}, fmt.Errorf("%w: a malformed launcher hello", ErrProtocol)
	}
	hello := Hello{maintenanceVersion: h.MaintenanceVersion, maintenanceHost: h.MaintenanceHost, challenge: h.Challenge, LauncherBuild: h.LauncherBuild, Launcher: h.Launcher, Account: *h.Account}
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

func (c *Client) lost(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.detached {
		return fmt.Errorf("%w: %w", cordon.ErrDetached, err)
	}
	return err
}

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
			kindLeftovers, kindMessage, kindReadTranscript, kindAntigravityCall, kindAntigravityWriter, kindMaintenance, kindMaintenanceResult:
			return nil, fmt.Errorf("%w: the launcher sent a %s frame", ErrProtocol, f.Kind)
		}
	}
}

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

func (c *Client) call(ctx context.Context, req frame) (*replyBody, error) {
	return c.callThen(ctx, req, nil)
}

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
		return fmt.Errorf("%w: %w", ErrAnswerLost, ctxErr)
	}
	return fmt.Errorf("%w: %w", ErrAnswerLost, c.lost(err))
}

func expectEmpty(reply *replyBody, runID string) error {
	if reply.Error != nil {
		return decodeError(reply.Error, runID)
	}
	if reply.End != nil || reply.CheckEnd != nil || reply.Started != nil || reply.Export != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil || reply.Antigravity != nil {
		return fmt.Errorf("%w: an answer where none belongs", ErrProtocol)
	}
	return nil
}

func (c *Client) Hello(ctx context.Context) (Hello, error) {
	cc, err := c.dial(ctx)
	if err != nil {
		return Hello{}, err
	}
	cc.close()
	return cc.hello, nil
}

func (c *Client) Launch(ctx context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.LaunchResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if !req.Class.RunsUnderCordon() {
		return cordon.LaunchResult{}, fmt.Errorf("cordonhost: runner class %q doesn't run under the cordon", req.Class)
	}
	c.starting.Add(1)
	defer c.starting.Add(-1)
	inputs, err := c.stageInputs(ctx, req.RunID, req.Inputs, req.InputBlobs)
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	defer func() { _ = os.RemoveAll(inputs) }()
	reply, err := c.start(ctx, req.Class, req.Seeder, req.RunID, req.Repository, req.BaseRef, req.BaseSHA, func(cc *clientConn, seed string) error {
		token := req.Token.Reveal()
		defer clear(token)
		return cc.send(frame{Kind: kindLaunch, Launch: &launchBody{
			RunnerClass: wireClass(req.Class), RunID: req.RunID, Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA,
			Prompt: req.Prompt, Instructions: req.HostInstructions, Args: req.Args, Token: token, RequireProof: req.RequireProof, Inputs: inputBodies(req.Inputs),
			AskUsage: req.AskUsage,
		}}, seed, inputs)
	})
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	return c.launchResult(reply, req.RunID, nil)
}

func (c *Client) launchResult(reply *replyBody, runID string, writer *runnerio.ACPWriterLaunch) (cordon.LaunchResult, error) {
	end, err := checkEnd(reply, false, writer)
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	res := cordon.LaunchResult{ExitCode: end.ExitCode, EndedBy: end.EndedBy, Writer: end.Writer}
	res.TranscriptPath, res.StderrPath, err = c.keepFailure(runID, end)
	return res, err
}

func inputBodies(files []runnerio.InputFile) []inputBody {
	listed := make([]inputBody, len(files))
	for i, f := range files {
		listed[i] = inputBody{Name: f.Name, Digest: f.Digest, SizeBytes: f.SizeBytes}
	}
	return listed
}

func (c *Client) Check(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.CheckResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if err := checkOutputBound(req.MaxOutputBytes); err != nil {
		return cordon.CheckResult{}, err
	}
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
		cc.closeWrite()
	}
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

func (cc *clientConn) send(f frame, trees ...string) error {
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	if err := writeFrame(cc.conn, f); err != nil {
		return err
	}
	for _, tree := range trees {
		if err := writeTree(cc.conn, tree); err != nil {
			return err
		}
	}
	return nil
}

func (cc *clientConn) closeWrite() {
	if w, ok := cc.conn.(interface{ CloseWrite() error }); ok && w.CloseWrite() == nil {
		return
	}
	_ = cc.conn.Close()
}

func (c *Client) launchLost(err error) error {
	return fmt.Errorf("%w: the launcher's connection closed mid-launch; the run keeps running: %w", cordon.ErrDetached, err)
}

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

func (c *Client) stagedInputs(runID string) string {
	return filepath.Join(c.cfg.ScratchRoot, "inputs", runID)
}

func (c *Client) stageInputs(
	ctx context.Context, runID string, files []runnerio.InputFile, blobs runnerio.InputBlobSource,
) (string, error) {
	dir := c.stagedInputs(runID)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", fmt.Errorf("cordonhost: input directory: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("cordonhost: remove earlier input files: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", fmt.Errorf("cordonhost: input directory: %w", err)
	}
	if err := cordon.StageInputs(ctx, dir, files, blobs); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("cordonhost: stage %s's input files: %w", runID, err)
	}
	return dir, nil
}

func checkEnd(reply *replyBody, recovery bool, writer *runnerio.ACPWriterLaunch) (*endBody, error) {
	end := reply.End
	if end == nil || reply.CheckEnd != nil || reply.Started != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil || reply.Antigravity != nil {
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
		if body != nil && len(body.Bytes) > runnerio.MaxFailureTranscriptBytes {
			return nil, fmt.Errorf("%w: a transcript over %d bytes", ErrProtocol, runnerio.MaxFailureTranscriptBytes)
		}
	}
	return end, checkEndWriter(reply, writer)
}

func checkEndWriter(reply *replyBody, writer *runnerio.ACPWriterLaunch) error {
	evidence := reply.End.Writer
	if reply.Export != nil {
		if evidence != nil {
			return fmt.Errorf("%w: an ACP writer's evidence outside the export it is for", ErrProtocol)
		}
		evidence = reply.Export.Writer
	}
	return cordon.CheckWriterEnd(writer, evidence, reply.End.EndedBy, reply.End.ExitCode)
}

func checkResult(reply *replyBody, recovery bool, maxBytes int64) (cordon.CheckResult, error) {
	end := reply.CheckEnd
	if end == nil || reply.End != nil || reply.Started != nil || reply.Export != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil || reply.Antigravity != nil {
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

func (c *Client) Export(ctx context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.ExportResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if res, ok, err := c.received(req.RunID, req.Writer); err != nil || ok {
		return res, err
	}
	_, res, err := c.fetch(ctx, frame{Kind: kindExport, Export: exportRequestOf(req)}, req.RunID, func(reply *replyBody) error {
		if reply.Error != nil {
			return decodeError(reply.Error, req.RunID)
		}
		if reply.End != nil || reply.Started != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil || reply.Antigravity != nil || reply.Export == nil {
			return fmt.Errorf("%w: an export reply with no export", ErrProtocol)
		}
		return cordon.CheckExportedWriter(req.RunID, req.Writer, reply.Export.Writer)
	})
	if err != nil {
		return cordon.ExportResult{}, err
	}
	return *res, nil
}

func exportRequestOf(req cordon.ExportRequest) *exportRequestBody {
	return &exportRequestBody{RunID: req.RunID, Transcript: req.Transcript, Sources: req.Sources, Writer: req.Writer}
}

func (c *Client) AuthenticateReleasedExport(
	ctx context.Context, runID, dir string, writer *runnerio.ACPWriterLaunch,
) error {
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
	return rec.verify(dir, writer)
}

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
	if reply.Started == nil || reply.End != nil || reply.CheckEnd != nil || reply.Export != nil || reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil || reply.Antigravity != nil {
		return false, fmt.Errorf("%w: a Started reply with no answer", ErrProtocol)
	}
	return *reply.Started, nil
}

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
	if body == nil || reply.End != nil || reply.CheckEnd != nil || reply.Started != nil || reply.Export != nil || reply.Leftovers != nil || reply.LiveTranscript != nil || reply.Antigravity != nil {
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
		reply.DeviceHold != nil || reply.Leftovers != nil || reply.Antigravity != nil {
		return nil, fmt.Errorf("%w: a live transcript reply with no answer", ErrProtocol)
	}
	if len(body.Bytes) > maxBytes {
		return nil, fmt.Errorf("%w: a live transcript reply of %d bytes, past the %d asked for", ErrProtocol, len(body.Bytes), maxBytes)
	}
	return body.Bytes, nil
}

func (c *Client) AntigravityCall(ctx context.Context, req cordon.AntigravityCallRequest) (cordon.AntigravityAnswer, error) {
	if !req.Operation.Valid() {
		return cordon.AntigravityAnswer{}, fmt.Errorf("cordonhost: unknown Antigravity operation %q", req.Operation)
	}
	reply, err := c.call(ctx, frame{
		Kind: kindAntigravityCall, RunnerClass: domain.BackendCordonedHostProcess,
		Antigravity: &antigravityCallBody{Home: req.Home.Locator(), Operation: req.Operation, RequireProof: req.RequireProof},
	})
	if err != nil {
		return cordon.AntigravityAnswer{}, err
	}
	if reply.Error != nil {
		return cordon.AntigravityAnswer{}, decodeError(reply.Error, "")
	}
	body := reply.Antigravity
	if body == nil || reply.End != nil || reply.CheckEnd != nil || reply.Started != nil || reply.Export != nil ||
		reply.DeviceHold != nil || reply.Leftovers != nil || reply.LiveTranscript != nil {
		return cordon.AntigravityAnswer{}, fmt.Errorf("%w: an Antigravity reply with no answer", ErrProtocol)
	}
	if len(body.Stdout) > cordon.MaxAntigravityAnswer || body.ExitCode < -1 || body.ExitCode > 255 {
		return cordon.AntigravityAnswer{}, fmt.Errorf("%w: an Antigravity answer of %d bytes with exit status %d",
			ErrProtocol, len(body.Stdout), body.ExitCode)
	}
	return cordon.AntigravityAnswer{
		ExitCode: body.ExitCode, Stdout: body.Stdout, Truncated: body.Truncated, SignedOut: body.SignedOut,
	}, nil
}

func (c *Client) Leftovers(ctx context.Context) (cordon.Leftovers, error) {
	reply, err := c.call(ctx, frame{Kind: kindLeftovers})
	if err != nil {
		return cordon.Leftovers{}, err
	}
	return leftoversOf(reply)
}

func leftoversOf(reply *replyBody) (cordon.Leftovers, error) {
	if reply.Error != nil {
		return cordon.Leftovers{}, decodeError(reply.Error, "")
	}
	body := reply.Leftovers
	if body == nil || reply.End != nil || reply.CheckEnd != nil || reply.Started != nil || reply.Export != nil || reply.DeviceHold != nil || reply.LiveTranscript != nil || reply.Antigravity != nil {
		return cordon.Leftovers{}, fmt.Errorf("%w: a leftovers reply with no answer", ErrProtocol)
	}
	left := cordon.Leftovers{Complete: body.Complete, Runs: body.Runs, Marked: body.Marked, Running: body.Running}
	if body.Runs == nil || body.Marked == nil || body.Running == nil || !left.Valid() {
		return cordon.Leftovers{}, fmt.Errorf("%w: a malformed leftovers reply", ErrProtocol)
	}
	return left, nil
}

func (c *Client) Starting() bool { return c.starting.Load() > 0 }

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

func (c *Client) Recover(ctx context.Context, req cordon.RecoverRequest) (cordon.RecoveryResult, error) {
	if !cordon.ValidRunID(req.RunID) {
		return cordon.RecoveryResult{}, fmt.Errorf("cordonhost: run id %q is not one plain path component", req.RunID)
	}
	if req.Export.RunID != req.RunID {
		return cordon.RecoveryResult{}, fmt.Errorf("cordonhost: recovering %s with %s's export", req.RunID, req.Export.RunID)
	}
	kept, ok, err := c.received(req.RunID, req.Export.Writer)
	if err != nil {
		return cordon.RecoveryResult{}, err
	}
	if ok {
		return cordon.RecoveryResult{Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited, Export: kept, Writer: kept.Writer}, nil
	}
	var end *endBody
	_, exp, err := c.fetch(ctx, frame{Kind: kindRecover, Recover: exportRequestOf(req.Export)}, req.RunID, func(reply *replyBody) error {
		if reply.Error != nil {
			return decodeError(reply.Error, req.RunID)
		}
		var err error
		end, err = checkEnd(reply, true, req.Export.Writer)
		return err
	})
	if err != nil {
		return cordon.RecoveryResult{}, err
	}
	res := cordon.RecoveryResult{Outcome: end.Outcome, EndedBy: end.EndedBy, ExitCode: end.ExitCode, Reason: end.Reason, Writer: end.Writer}
	if exp != nil {
		res.Export, res.Writer = *exp, exp.Writer
	}
	res.TranscriptPath, res.StderrPath, err = c.keepFailure(req.RunID, end)
	return res, err
}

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
		errs = append(errs,
			os.RemoveAll(filepath.Join(c.cfg.ScratchRoot, "runs", id)), os.RemoveAll(c.stagedInputs(id)), c.receipt(id).release())
	}
	return errors.Join(errs...)
}

type ClassSuite struct {
	client *Client
	class  domain.RunnerBackendClass
}

func (c *Client) Suite(class domain.RunnerBackendClass) ClassSuite {
	return ClassSuite{client: c, class: class}
}

func (s ClassSuite) Full(ctx context.Context) error { return s.run(ctx, kindFull) }

func (s ClassSuite) ProbeBeforeJob(ctx context.Context) error { return s.run(ctx, kindProbeBeforeJob) }

func (s ClassSuite) run(ctx context.Context, k kind) error {
	reply, err := s.client.call(ctx, frame{Kind: k, RunnerClass: s.class})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	return expectEmpty(reply, "")
}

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
