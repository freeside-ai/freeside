package cordonhost

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const recordTimeout = 2 * time.Minute

type served interface {
	Class() domain.RunnerBackendClass
	Launch(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error)
	Check(context.Context, cordon.CheckRequest) (cordon.CheckResult, error)
	Started(context.Context, string) (bool, error)
	DeviceHold(context.Context, string) (*cordon.DeviceHold, error)
	ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error)
	AntigravityCall(context.Context, cordon.AntigravityCallRequest) (cordon.AntigravityAnswer, error)
	AntigravityWriter(context.Context, cordon.AntigravityWriterRequest) (cordon.LaunchResult, error)
	Leftovers(context.Context) (cordon.Leftovers, error)
	RequestCancellation(context.Context, string) error
	SendMessage(context.Context, string, int64, string, string) error
	Recover(context.Context, cordon.RecoverRequest) (cordon.RecoveryResult, error)
	Export(context.Context, cordon.ExportRequest) (cordon.ExportResult, error)
	RecoverCheck(context.Context, cordon.CheckRecoverRequest) (cordon.CheckResult, error)
	ReleaseFinished(context.Context, []string) error
	Detach()
	HostFacts() (cordon.HostFacts, error)
	ConfigurationDigest() domain.Digest
	Full(context.Context) error
	ProbeBeforeJob(context.Context) error
}

type backendAndSuite struct {
	*cordon.Backend
	*cordon.Suite
}

type ServerConfig struct {
	Maintenance   *MaintenanceGate
	LauncherBuild string
	Classes       []ServedClass
	Account       Account
	SeedRoot      string
	Logger        *slog.Logger
}

type ServedClass struct {
	Backend *cordon.Backend
	Suite   *cordon.Suite
}

type Server struct {
	maintenance   *MaintenanceGate
	launcherBuild string
	launcher      string
	backends      []served
	backend       served
	account       Account
	seedRoot      string
	logger        *slog.Logger
	awake         *awakeHolder
	readPressure  func() (cordon.MemoryPressure, error)
	exporting     runLocks
	desktop       chan struct{}
	onFrame       func(kind)

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	ln     net.Listener
	closed bool
	wg     sync.WaitGroup
}

func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.LauncherBuild == "" || cfg.Logger == nil {
		return nil, errors.New("cordonhost: a server needs a launcher build and a logger")
	}
	backends := make([]served, 0, len(cfg.Classes))
	for _, c := range cfg.Classes {
		if c.Backend == nil || c.Suite == nil {
			return nil, errors.New("cordonhost: a served class needs a backend and its suite")
		}
		backends = append(backends, backendAndSuite{c.Backend, c.Suite})
	}
	s, err := newServer(cfg.LauncherBuild, backends, cfg.Account, cfg.SeedRoot, cfg.Logger)
	if err == nil {
		s.maintenance = cfg.Maintenance
	}
	return s, err
}

func newServer(launcherBuild string, backends []served, account Account, seedRoot string, logger *slog.Logger) (*Server, error) {
	if len(backends) == 0 || backends[0].Class() != domain.BackendCordonedHostProcess {
		return nil, errors.New("cordonhost: a server's first class is the cordoned one")
	}
	for i, b := range backends {
		if slices.ContainsFunc(backends[:i], func(o served) bool { return o.Class() == b.Class() }) {
			return nil, fmt.Errorf("cordonhost: a server serves %s twice", b.Class())
		}
	}
	if account.Name == "" || !filepath.IsAbs(seedRoot) {
		return nil, errors.New("cordonhost: a server needs its account and an absolute seed root")
	}
	if err := os.MkdirAll(seedRoot, 0o700); err != nil {
		return nil, fmt.Errorf("cordonhost: seed root: %w", err)
	}
	entries, err := os.ReadDir(seedRoot)
	if err != nil {
		return nil, fmt.Errorf("cordonhost: seed root: %w", err)
	}
	for _, e := range entries {
		if cordon.ValidRunID(e.Name()) {
			if err := os.RemoveAll(filepath.Join(seedRoot, e.Name())); err != nil {
				return nil, fmt.Errorf("cordonhost: remove a stale seed: %w", err)
			}
		}
	}
	return &Server{
		launcherBuild: launcherBuild, launcher: rand.Text(), backends: backends, backend: backends[0], account: account, seedRoot: seedRoot, logger: logger,
		awake: &awakeHolder{logger: logger}, readPressure: cordon.ReadMemoryPressure, exporting: runLocks{held: map[string]chan struct{}{}},
		desktop: make(chan struct{}, 1),
		conns:   map[net.Conn]struct{}{},
	}, nil
}

func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return net.ErrClosed
	}
	s.ln = ln
	s.mu.Unlock()
	for {
		conn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			return err
		}
		if !s.track(conn) {
			_ = conn.Close()
			return nil
		}
		go func() {
			defer s.wg.Done()
			defer s.untrack(conn)
			s.serveConn(conn)
		}()
	}
}

func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	ln := s.ln
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, b := range s.backends {
		b.Detach()
	}
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	s.wg.Wait()
}

func (s *Server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Add(1)
	s.conns[c] = struct{}{}
	return true
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	_ = c.Close()
}

type connection struct {
	conn     net.Conn
	writeMu  sync.Mutex
	acks     chan recordedBody
	gone     chan struct{}
	goneOnce sync.Once
}

func (c *connection) write(f frame) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeFrame(c.conn, f)
}

func (c *connection) reply(reply *replyBody, stream string) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := writeFrame(c.conn, frame{Kind: kindReply, Reply: reply}); err != nil {
		return err
	}
	if stream == "" {
		return nil
	}
	return writeTree(c.conn, stream)
}

func (c *connection) leave() { c.goneOnce.Do(func() { close(c.gone) }) }

type connKey struct{}

func ConnectionRecorder() cordon.ConformanceRecorder { return connectionRecorder{} }

type connectionRecorder struct{}

func (connectionRecorder) RecordBackendConformance(ctx context.Context, record domain.BackendConformance) error {
	c, ok := ctx.Value(connKey{}).(*connection)
	if !ok {
		return errors.New("cordonhost: no client to record to")
	}
	body := &recordBody{
		Backend: record.Backend, Outcome: record.Outcome, ConfigurationDigest: record.ConfigurationDigest,
		Capabilities: record.Capabilities, ProvedAt: record.ProvedAt,
	}
	if err := c.write(frame{Kind: kindRecord, Record: body}); err != nil {
		return fmt.Errorf("cordonhost: send the record: %w", err)
	}
	timer := time.NewTimer(recordTimeout)
	defer timer.Stop()
	select {
	case ack := <-c.acks:
		if ack.Error != "" {
			return fmt.Errorf("cordonhost: the client refused the record: %s", boundText(ack.Error))
		}
		return nil
	case <-c.gone:
		return errors.New("cordonhost: the client left before it recorded")
	case <-timer.C:
		return errors.New("cordonhost: the client did not answer the record in time")
	}
}

func (s *Server) serveConn(conn net.Conn) {
	c := &connection{conn: conn, acks: make(chan recordedBody, 1), gone: make(chan struct{})}
	hello, err := readFrame(conn, true)
	if err != nil {
		if !errors.Is(err, io.EOF) {
			s.logger.Warn("cordon host: a client's hello", "error", err)
		}
		return
	}
	s.saw(hello.Kind)
	if hello.Kind != kindHello || hello.Hello == nil {
		s.logger.Warn("cordon host: a client sent no hello")
		return
	}
	if hello.Hello.LauncherBuild != s.launcherBuild {
		s.logger.Warn("cordon host: refused a client of another build", "client", boundText(hello.Hello.LauncherBuild), "launcher", s.launcherBuild)
		_ = c.write(frame{Kind: kindHello, Hello: &helloBody{LauncherBuild: s.launcherBuild}})
		return
	}
	answer := s.hello()
	if hello.Hello.MaintenanceVersion == maintenanceVersion && s.maintenance.enabled(s.account) && s.maintenance.Host != domain.DaemonHostID {
		answer.MaintenanceVersion = maintenanceVersion
		answer.MaintenanceHost = s.maintenance.Host
		answer.Challenge = rand.Text()
	}
	if err := c.write(frame{Kind: kindHello, Hello: answer}); err != nil {
		return
	}
	req, err := readFrame(conn, false)
	if err != nil {
		if !errors.Is(err, io.EOF) {
			s.logger.Warn("cordon host: a client's request", "error", err)
		}
		return
	}
	s.saw(req.Kind)
	if req.Kind == kindMaintenance {
		s.serveMaintenance(c, answer.Challenge, *req.Maintenance)
		return
	}
	if req.Kind == kindRecover || req.Kind == kindExport {
		release := s.awake.hold()
		defer release()
	}
	reply, stream := s.handle(c, req)
	if err := c.reply(reply, stream); err != nil {
		s.logger.Info("cordon host: the client left before the reply ended", "kind", req.Kind, "error", err)
	}
}

func (s *Server) saw(k kind) {
	if s.onFrame != nil {
		s.onFrame(k)
	}
}

func (s *Server) hello() *helloBody {
	h := &helloBody{LauncherBuild: s.launcherBuild, Launcher: s.launcher, Account: &s.account}
	for _, b := range s.backends {
		h.Configurations = append(h.Configurations, configurationBody{RunnerClass: b.Class(), Digest: b.ConfigurationDigest()})
	}
	if level, err := s.readPressure(); err != nil {
		s.logger.Warn("cordon host: read the host's memory pressure", "error", err)
	} else {
		reported := int(level)
		h.MemoryPressure = &reported
	}
	facts, err := s.backend.HostFacts()
	if err != nil {
		s.logger.Warn("cordon host: read the launcher's approvals", "error", err)
		return h
	}
	h.Facts = &factsBody{
		ScreenRecording: facts.ScreenRecording, Accessibility: facts.Accessibility,
		DesktopSession: facts.DesktopSession, Console: facts.Console, Covered: facts.Covered,
	}
	return h
}

func (s *Server) handle(c *connection, req frame) (*replyBody, string) {
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), connKey{}, c))
	defer cancel()
	starts := req.Kind == kindLaunch || req.Kind == kindCheck || req.Kind == kindAntigravityWriter
	var staged, runID string
	var token runnerio.SetupToken
	var inputs []runnerio.InputFile
	var writer cordon.AntigravityWriterRequest
	var refusal *replyBody
	switch req.Kind {
	case kindLaunch:
		runID = req.Launch.RunID
		staged, token, inputs, refusal = s.receiveLaunch(c.conn, req.Launch)
	case kindCheck:
		runID = req.Check.RunID
		staged, refusal = s.receiveCheck(c.conn, req.Check)
	case kindAntigravityWriter:
		runID = req.Writer.Launch.RunID
		staged, writer, refusal = s.receiveAntigravityWriter(c.conn, req.Writer)
	case kindHello, kindCancel, kindRecord, kindRecorded, kindStarted, kindRequestCancellation, kindRecover,
		kindRecoverCheck, kindReleaseFinished, kindExport, kindFull, kindProbeBeforeJob, kindDeviceHold,
		kindLeftovers, kindMessage, kindReadTranscript, kindAntigravityCall, kindReply, kindMaintenance, kindMaintenanceResult:
	}
	if refusal != nil {
		return refusal, ""
	}
	if staged != "" {
		defer func() {
			if err := os.RemoveAll(staged); err != nil {
				s.logger.Warn("cordon host: remove a staged seed", "run", runID, "error", err)
			}
		}()
	}
	go s.read(c, cancel, starts)
	switch req.Kind {
	case kindLaunch:
		return s.launch(ctx, req.Launch, staged, token, inputs), ""
	case kindCheck:
		return s.check(ctx, req.Check, staged), ""
	case kindAntigravityWriter:
		return s.antigravityWriter(ctx, writer), ""
	case kindRecover:
		return s.recover(ctx, req.Recover)
	case kindRecoverCheck:
		return s.recoverCheck(ctx, req.RecoverCheck), ""
	case kindExport:
		return s.export(ctx, req.Export)
	case kindStarted:
		return s.started(ctx, req.RunID), ""
	case kindDeviceHold:
		hold, err := s.backend.DeviceHold(ctx, req.RunID)
		if err != nil {
			return refuse(err), ""
		}
		body := &deviceHoldBody{}
		if hold != nil {
			body.Reason, body.Devices = hold.Reason, hold.Devices
		}
		return &replyBody{DeviceHold: body}, ""
	case kindLeftovers:
		return s.leftovers(ctx), ""
	case kindReadTranscript:
		return s.readTranscript(ctx, req.ReadTranscript), ""
	case kindAntigravityCall:
		return s.antigravityCall(ctx, req.RunnerClass, req.Antigravity), ""
	case kindRequestCancellation:
		return refuse(s.backend.RequestCancellation(ctx, req.RunID)), ""
	case kindMessage:
		return refuse(s.message(ctx, req.Message)), ""
	case kindReleaseFinished:
		return refuse(s.backend.ReleaseFinished(ctx, req.RunIDs)), ""
	case kindFull:
		return s.prove(req.RunnerClass, func(b served) error { return s.full(ctx, b) }), ""
	case kindProbeBeforeJob:
		return s.prove(req.RunnerClass, func(b served) error { return b.ProbeBeforeJob(ctx) }), ""
	case kindHello, kindCancel, kindRecord, kindRecorded, kindReply, kindMaintenance, kindMaintenanceResult:
	}
	return refuse(fmt.Errorf("%w: a %s frame is not a request", ErrProtocol, req.Kind)), ""
}

func (s *Server) message(ctx context.Context, m *messageBody) error {
	if len(m.CommandID) > domain.MaxOperatorMessageCommandIDBytes {
		return fmt.Errorf("%w: a command id of %d bytes", ErrProtocol, len(m.CommandID))
	}
	return s.backend.SendMessage(ctx, m.RunID, m.Ordinal, m.CommandID, m.Text)
}

func (s *Server) readTranscript(ctx context.Context, req *transcriptReadBody) *replyBody {
	if err := liveTranscriptRead(req.RunID, req.Offset, req.MaxBytes); err != nil {
		return refuse(err)
	}
	data, err := s.backend.ReadLiveTranscript(ctx, req.RunID, req.Offset, req.MaxBytes)
	if err != nil {
		return refuse(err)
	}
	return &replyBody{LiveTranscript: &liveTranscriptBody{Bytes: data}}
}

func (s *Server) antigravityCall(ctx context.Context, class domain.RunnerBackendClass, req *antigravityCallBody) *replyBody {
	b, err := s.serving(class)
	if err != nil {
		return refuse(err)
	}
	home, err := cordon.ParseAntigravityHome(req.Home)
	if err != nil {
		return refuse(err)
	}
	answer, err := b.AntigravityCall(ctx, cordon.AntigravityCallRequest{
		Home: home, Operation: req.Operation, RequireProof: req.RequireProof,
	})
	var blocked *cordon.BlockedError
	if errors.As(err, &blocked) {
		return refuse(fmt.Errorf("%w: %s", cordon.ErrRunEndUnproven, blocked.Error()))
	}
	if err != nil {
		return refuse(err)
	}
	return &replyBody{Antigravity: &antigravityAnswerBody{
		ExitCode: answer.ExitCode, Stdout: answer.Stdout, Truncated: answer.Truncated, SignedOut: answer.SignedOut,
	}}
}

func (s *Server) serving(class domain.RunnerBackendClass) (served, error) {
	for _, b := range s.backends {
		if b.Class() == class {
			return b, nil
		}
	}
	return nil, fmt.Errorf("%w: the launcher serves no %s", cordon.ErrUncordonedClass, boundText(string(class)))
}

func (s *Server) prove(class domain.RunnerBackendClass, pass func(served) error) *replyBody {
	b, err := s.serving(class)
	if err != nil {
		return refuse(err)
	}
	return refuse(pass(b))
}

func (s *Server) full(ctx context.Context, b served) error {
	facts, err := b.HostFacts()
	if err != nil || facts.PassUsesDesktop(b.Class()) {
		select {
		case s.desktop <- struct{}{}:
			defer func() { <-s.desktop }()
		default:
			return ErrDesktopBusy
		}
	}
	return b.Full(ctx)
}

func (s *Server) takeDesktop(ctx context.Context, class domain.RunnerBackendClass) (release func(), err error) {
	if !class.NeedsDesktopControl() {
		return func() {}, nil
	}
	var gone <-chan struct{}
	if c, ok := ctx.Value(connKey{}).(*connection); ok {
		gone = c.gone
	}
	errGone := errors.New("cordonhost: the client left before its launch had the host's desktop")
	select {
	case s.desktop <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-gone:
		return nil, errGone
	}
	release = func() { <-s.desktop }
	select {
	case <-gone:
		release()
		return nil, errGone
	default:
		return release, nil
	}
}

func (s *Server) read(c *connection, cancel context.CancelFunc, starts bool) {
	defer c.leave()
	for {
		f, err := readFrame(c.conn, false)
		if err != nil {
			if !starts {
				cancel()
			}
			return
		}
		s.saw(f.Kind)
		switch {
		case f.Kind == kindCancel && starts:
			cancel()
		case f.Kind == kindRecorded:
			select {
			case c.acks <- *f.Recorded:
			default:
				s.logger.Warn("cordon host: a client answered a record nobody sent")
				if !starts {
					cancel()
				}
				return
			}
		default:
			s.logger.Warn("cordon host: a client sent a stray frame", "kind", f.Kind)
			if !starts {
				cancel()
			}
			return
		}
	}
}

func (s *Server) leftovers(ctx context.Context) *replyBody {
	left, err := s.backend.Leftovers(ctx)
	if err != nil {
		s.logger.Warn("cordon host: read what is left on the host", "error", err)
		left.Complete = false
	}
	entries, err := os.ReadDir(s.seedRoot)
	if err != nil {
		return refuse(fmt.Errorf("cordonhost: seed root: %w", err))
	}
	for _, e := range entries {
		if cordon.ValidRunID(e.Name()) {
			left.Runs = append(left.Runs, e.Name())
		}
	}
	left = left.Bounded()
	return &replyBody{Leftovers: &leftoversBody{Complete: left.Complete, Runs: left.Runs, Marked: left.Marked, Running: left.Running}}
}

func (s *Server) receiveLaunch(r io.Reader, req *launchBody) (string, runnerio.SetupToken, []runnerio.InputFile, *replyBody) {
	token, err := runnerio.NewSetupToken(req.Token)
	clear(req.Token)
	if err != nil {
		return "", runnerio.SetupToken{}, nil, refuse(fmt.Errorf("cordonhost: the launch's token: %w", err))
	}
	inputs := inputFiles(req.Inputs)
	if err := cordon.ValidateInputs(inputs); err != nil {
		return "", runnerio.SetupToken{}, nil, refuse(fmt.Errorf("%w: %w", ErrProtocol, err))
	}
	staged, refusal := s.stageSeedAndInputs(r, req.RunID, inputs)
	if refusal != nil {
		return "", runnerio.SetupToken{}, nil, refusal
	}
	return staged, token, inputs, nil
}

func inputFiles(listed []inputBody) []runnerio.InputFile {
	files := make([]runnerio.InputFile, len(listed))
	for i, f := range listed {
		files[i] = runnerio.InputFile{Name: f.Name, Digest: f.Digest, SizeBytes: f.SizeBytes}
	}
	return files
}

func (s *Server) stageSeedAndInputs(r io.Reader, runID string, inputs []runnerio.InputFile) (string, *replyBody) {
	staged, refusal := s.stageSeed(r, runID)
	if refusal != nil {
		return "", refusal
	}
	if err := readTree(r, filepath.Join(staged, stagedInputsDir), inputRules(inputs)); err != nil {
		if rmErr := os.RemoveAll(staged); rmErr != nil {
			s.logger.Warn("cordon host: remove a staged seed", "run", runID, "error", rmErr)
		}
		return "", refuse(fmt.Errorf("cordonhost: receive %s's input files: %w", runID, err))
	}
	return staged, nil
}

func (s *Server) receiveCheck(r io.Reader, req *checkBody) (string, *replyBody) {
	if _, err := s.serving(requestClass(req.RunnerClass)); err != nil {
		return "", refuse(err)
	}
	if err := checkOutputBound(req.MaxOutputBytes); err != nil {
		return "", refuse(err)
	}
	return s.stageSeed(r, req.RunID)
}

func (s *Server) stageSeed(r io.Reader, runID string) (string, *replyBody) {
	if !cordon.ValidRunID(runID) {
		return "", refuse(fmt.Errorf("cordonhost: run id %q is not one plain path component", runID))
	}
	staged := filepath.Join(s.seedRoot, runID)
	if err := os.Mkdir(staged, 0o700); err != nil {
		return "", refuse(fmt.Errorf("cordonhost: stage %s's seed: %w", runID, err))
	}
	if err := readTree(r, filepath.Join(staged, "tree"), seedRules); err != nil {
		if rmErr := os.RemoveAll(staged); rmErr != nil {
			s.logger.Warn("cordon host: remove a staged seed", "run", runID, "error", rmErr)
		}
		return "", refuse(fmt.Errorf("cordonhost: receive %s's seed: %w", runID, err))
	}
	return staged, nil
}

func (s *Server) launch(ctx context.Context, req *launchBody, staged string, token runnerio.SetupToken, inputs []runnerio.InputFile) *replyBody {
	release := s.awake.hold()
	defer release()
	class := requestClass(req.RunnerClass)
	s.logger.Info("cordon host: launch", "run", req.RunID, "class", class)
	backend, err := s.serving(class)
	if err != nil {
		s.logger.Warn("cordon host: launch refused", "run", req.RunID, "error", err)
		return refuse(err)
	}
	releaseDesktop, err := s.takeDesktop(ctx, class)
	if err != nil {
		return refuse(err)
	}
	defer releaseDesktop()
	res, err := backend.Launch(ctx, cordon.LaunchRequest{
		Class: class, RunID: req.RunID, Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA,
		Prompt: req.Prompt, HostInstructions: req.Instructions, Args: req.Args, Token: token, RequireProof: req.RequireProof,
		Seeder: &stagedSeed{
			tree: filepath.Join(staged, "tree"), repository: req.Repository, baseRef: req.BaseRef, baseSHA: req.BaseSHA,
		},
		Inputs: inputs, InputBlobs: stagedInputsOf(filepath.Join(staged, stagedInputsDir), inputs),
		AskUsage: req.AskUsage,
	})
	if err != nil {
		s.logger.Warn("cordon host: launch refused or blocked", "run", req.RunID, "error", err)
		return refuse(err)
	}
	s.logger.Info("cordon host: launch ended", "run", req.RunID, "ended_by", res.EndedBy, "exit_code", res.ExitCode)
	return &replyBody{End: failedEnd(endBody{EndedBy: res.EndedBy, ExitCode: res.ExitCode, Writer: res.Writer}, res.TranscriptPath, res.StderrPath)}
}

func (s *Server) check(ctx context.Context, req *checkBody, staged string) *replyBody {
	release := s.awake.hold()
	defer release()
	class := requestClass(req.RunnerClass)
	s.logger.Info("cordon host: check", "run", req.RunID, "class", class)
	backend, err := s.serving(class)
	if err != nil {
		return refuse(err)
	}
	releaseDesktop, err := s.takeDesktop(ctx, class)
	if err != nil {
		return refuse(err)
	}
	defer releaseDesktop()
	res, err := backend.Check(ctx, cordon.CheckRequest{
		Class: class, RunID: req.RunID, Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA,
		Argv: req.Argv, MaxOutputBytes: req.MaxOutputBytes, RequireProof: req.RequireProof,
		Seeder: &stagedSeed{
			tree: filepath.Join(staged, "tree"), repository: req.Repository, baseRef: req.BaseRef, baseSHA: req.BaseSHA,
		},
	})
	if err != nil {
		s.logger.Warn("cordon host: check refused or blocked", "run", req.RunID, "error", err)
		return refuse(err)
	}
	s.logger.Info("cordon host: check ended", "run", req.RunID, "ended_by", res.EndedBy, "exit_code", res.ExitCode)
	return &replyBody{CheckEnd: checkEndOf(res)}
}

func (s *Server) isStaged(runID string) bool {
	_, err := os.Lstat(filepath.Join(s.seedRoot, runID))
	return !errors.Is(err, os.ErrNotExist)
}

func receivedNotStarted(runID string) error {
	return fmt.Errorf("%w: %s was received and hasn't started", cordon.ErrRunEndUnproven, runID)
}

func (s *Server) started(ctx context.Context, runID string) *replyBody {
	stagedBeforeAsking := cordon.ValidRunID(runID) && s.isStaged(runID)
	started, err := s.backend.Started(ctx, runID)
	if err == nil && !started && stagedBeforeAsking {
		err = receivedNotStarted(runID)
	}
	if err != nil {
		return refuse(err)
	}
	return &replyBody{Started: &started}
}

func (s *Server) recoverCheck(ctx context.Context, req *recoverCheckBody) *replyBody {
	if err := checkOutputBound(req.MaxOutputBytes); err != nil {
		return refuse(err)
	}
	release := s.awake.hold()
	defer release()
	res, err := s.backend.RecoverCheck(ctx, cordon.CheckRecoverRequest{RunID: req.RunID, MaxOutputBytes: req.MaxOutputBytes})
	if errors.Is(err, cordon.ErrNoRun) && s.isStaged(req.RunID) {
		err = receivedNotStarted(req.RunID)
	}
	if err != nil {
		return refuse(err)
	}
	s.logger.Info("cordon host: recovered a check", "run", req.RunID, "ended_by", res.EndedBy)
	return &replyBody{CheckEnd: checkEndOf(res)}
}

func checkEndOf(res cordon.CheckResult) *checkEndBody {
	return &checkEndBody{
		EndedBy: res.EndedBy, ExitCode: res.ExitCode, Output: res.Output, Truncated: res.Truncated,
		Reason: boundText(res.Reason),
	}
}

func (s *Server) recover(ctx context.Context, body *exportRequestBody) (*replyBody, string) {
	req := body.request()
	unlock, err := s.exporting.lock(ctx, req.RunID)
	if err != nil {
		return refuse(err), ""
	}
	defer unlock()
	res, err := s.backend.Recover(ctx, cordon.RecoverRequest{RunID: req.RunID, Export: req})
	if err != nil {
		return refuse(err), ""
	}
	s.logger.Info("cordon host: recovered", "run", req.RunID, "outcome", res.Outcome)
	if res.Outcome == cordon.RecoveryExported {
		end := &endBody{Outcome: res.Outcome, EndedBy: cordon.EndedByExited}
		return &replyBody{End: end, Export: &exportReplyBody{BaseSHA: res.Export.BaseSHA, Writer: res.Export.Writer}}, res.Export.Dir
	}
	end := endBody{Outcome: res.Outcome, EndedBy: res.EndedBy, ExitCode: res.ExitCode, Reason: boundText(res.Reason), Writer: res.Writer}
	return &replyBody{End: failedEnd(end, res.TranscriptPath, res.StderrPath)}, ""
}

func (s *Server) export(ctx context.Context, body *exportRequestBody) (*replyBody, string) {
	req := body.request()
	unlock, err := s.exporting.lock(ctx, req.RunID)
	if err != nil {
		return refuse(err), ""
	}
	defer unlock()
	res, err := s.backend.Export(ctx, req)
	if errors.Is(err, cordon.ErrAlreadyExported) {
		var rec cordon.RecoveryResult
		rec, err = s.backend.Recover(ctx, cordon.RecoverRequest{RunID: req.RunID, Export: req})
		switch {
		case err != nil:
		case rec.Outcome == cordon.RecoveryCanceled:
			err = fmt.Errorf("%w: %w: %s", cordon.ErrCanceled, cordon.ErrNotExportable, req.RunID)
		case rec.Outcome != cordon.RecoveryExported:
			err = fmt.Errorf("%w: %s recovered %s", cordon.ErrNotExportable, req.RunID, rec.Outcome)
		default:
			res = rec.Export
		}
	}
	if err != nil {
		s.logger.Warn("cordon host: export refused", "run", req.RunID, "error", err)
		return refuse(err), ""
	}
	s.logger.Info("cordon host: exported", "run", req.RunID)
	return &replyBody{Export: &exportReplyBody{BaseSHA: res.BaseSHA, Writer: res.Writer}}, res.Dir
}

func (b *exportRequestBody) request() cordon.ExportRequest {
	return cordon.ExportRequest{RunID: b.RunID, Transcript: b.Transcript, Sources: b.Sources, Writer: b.Writer}
}

type runLocks struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

func (l *runLocks) lock(ctx context.Context, runID string) (func(), error) {
	for {
		l.mu.Lock()
		freed, busy := l.held[runID]
		if !busy {
			mine := make(chan struct{})
			l.held[runID] = mine
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				delete(l.held, runID)
				l.mu.Unlock()
				close(mine)
			}, nil
		}
		l.mu.Unlock()
		select {
		case <-freed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func failedEnd(end endBody, transcriptPath, stderrPath string) *endBody {
	failed := end.EndedBy == cordon.EndedByStalled || (end.EndedBy == cordon.EndedByExited && end.ExitCode != 0)
	if failed && end.Outcome != cordon.RecoveryCanceled && end.Outcome != cordon.RecoveryLost {
		end.Transcript, end.Stderr = readFailureBody(transcriptPath), readFailureBody(stderrPath)
	}
	return &end
}

func readFailureBody(path string) *failureBody {
	if path == "" {
		return nil
	}
	f, err := os.Open(path) //nolint:gosec // G304: a path the backend's own result names, under its runs root
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > runnerio.MaxFailureTranscriptBytes {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(f, runnerio.MaxFailureTranscriptBytes+1))
	if err != nil || len(body) > runnerio.MaxFailureTranscriptBytes {
		return nil
	}
	return &failureBody{Bytes: body}
}

func refuse(err error) *replyBody {
	if err == nil {
		return &replyBody{}
	}
	return &replyBody{Error: encodeError(err)}
}

const stagedInputsDir = "inputs"

type stagedInputs struct {
	dir   string
	names map[domain.Digest]string
}

func stagedInputsOf(dir string, files []runnerio.InputFile) runnerio.InputBlobSource {
	if len(files) == 0 {
		return nil
	}
	names := make(map[domain.Digest]string, len(files))
	for _, f := range files {
		names[f.Digest] = filepath.FromSlash(string(f.Name))
	}
	return stagedInputs{dir: dir, names: names}
}

func (s stagedInputs) OpenContext(_ context.Context, digest domain.Digest) (io.ReadCloser, error) {
	name, ok := s.names[digest]
	if !ok {
		return nil, fmt.Errorf("cordonhost: the launch listed no input file with digest %s", digest)
	}
	return os.OpenInRoot(s.dir, name)
}

type stagedSeed struct {
	tree                         string
	repository, baseRef, baseSHA string
}

func (s *stagedSeed) FetchBaseWorktree(_ context.Context, repository, baseRef, baseSHA, dir string) error {
	if repository != s.repository || baseRef != s.baseRef || baseSHA != s.baseSHA {
		return errors.New("cordonhost: the staged seed is another base's")
	}
	return os.Rename(s.tree, dir)
}

type NoForgeSeeder struct{}

func (NoForgeSeeder) FetchBaseWorktree(context.Context, string, string, string, string) error {
	return errors.New("cordonhost: the launcher holds no forge credential; a launch brings its seed")
}
