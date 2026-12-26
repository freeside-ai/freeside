package cordon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const acpResultVersion = "freeside.cordon.acp-result/v1"

type AntigravitySessionRequest struct {
	Class        domain.RunnerBackendClass
	RunID        string
	Repository   string
	BaseRef      string
	HeadSHA      string
	Prompt       []byte
	Model        string
	Home         AntigravityHome
	RequireProof bool
	Checkout     Seeder
}

type AntigravitySessionResult struct {
	Launch  LaunchResult
	Turns   []acp.TurnResult
	Failure string
}

type acpResultRecord struct {
	Version   string     `json:"version"`
	RunID     string     `json:"run_id"`
	Relay     acp.Result `json:"relay"`
	SignedOut bool       `json:"signed_out,omitempty"`
}

func (b *Backend) AntigravitySession(ctx context.Context, req AntigravitySessionRequest) (AntigravitySessionResult, error) {
	if err := req.validate(); err != nil {
		return AntigravitySessionResult{}, err
	}
	if err := b.askBeforeAntigravity(ctx, req.Class, req.RequireProof); err != nil {
		return AntigravitySessionResult{}, err
	}
	paths := b.antigravityPaths(req.Home)
	l, err := b.claimLaunchUnder(req.RunID, func(l layout) []byte { return paths.rules(b.rules, l) })
	if err != nil {
		return AntigravitySessionResult{}, err
	}
	if err := req.Checkout.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.HeadSHA, l.checkout); err != nil {
		return AntigravitySessionResult{}, fmt.Errorf("cordon: copy the session's checkout: %w", err)
	}
	if err := removeRepositoryConfiguration(l.checkout); err != nil {
		return AntigravitySessionResult{}, err
	}
	if err := stageAntigravitySession(paths, l, req.Prompt); err != nil {
		return AntigravitySessionResult{}, err
	}
	if err := b.antigravityStartRefusal(ctx); err != nil {
		return AntigravitySessionResult{}, err
	}
	launch, err := b.supervise(ctx, l, supervisorRequest{
		RunID: req.RunID, Kind: kindAntigravitySession,
		Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.HeadSHA, Model: req.Model,
		Program: supervisedProcess{
			Argv: b.programArgv(l, paths.program, antigravitySessionArgs(l.agyGemini, l.agySettings)...),
			Dir:  l.checkout,
			Env:  antigravityEnv(b.cfg, l),
		},
	}, nil)
	if err != nil {
		return AntigravitySessionResult{}, err
	}
	rec, err := readACPResult(l, req.RunID)
	if errors.Is(err, os.ErrNotExist) && launch.EndedBy == EndedByCanceled {
		return AntigravitySessionResult{Launch: launch}, nil
	}
	if err != nil {
		return AntigravitySessionResult{}, err
	}
	res := AntigravitySessionResult{Launch: launch, Turns: rec.Relay.Turns, Failure: rec.Relay.Failure}
	if rec.SignedOut {
		return res, ErrAntigravitySignedOut
	}
	return res, nil
}

func stageAntigravitySession(paths antigravityPaths, l layout, prompt []byte) error {
	if err := stageAntigravityRelay(paths, l, prompt); err != nil {
		return err
	}
	if err := os.Mkdir(l.messages, 0o700); err != nil {
		return fmt.Errorf("cordon: create the inbox: %w", err)
	}
	return nil
}

func stageAntigravityRelay(paths antigravityPaths, l layout, prompt []byte) error {
	if err := stageAntigravityHome(paths.home, l.agyHome); err != nil {
		return err
	}
	settings := antigravitySessionSettings(paths.token(), filepath.Join(l.agyGemini, antigravityTokenFile))
	for _, f := range []struct {
		path string
		body []byte
	}{{l.agySettings, settings}, {l.prompt, prompt}} {
		if err := writeExclusive(f.path, f.body); err != nil {
			return err
		}
	}
	return nil
}

func antigravitySessionSettings(signIns ...string) []byte {
	deny := []string{"read_url(*)", "execute_url(*)", "download_url(*)", "mcp(*)"}
	for _, path := range signIns {
		deny = append(deny, "read_file("+path+")")
	}
	body, err := json.Marshal(map[string]any{
		"permissions": map[string][]string{"allow": {}, "deny": deny},
	})
	if err != nil {
		panic(fmt.Sprintf("marshal the Antigravity session settings: %v", err))
	}
	return body
}

func antigravitySessionArgs(geminiDir, settings string) []string {
	return []string{"acp", "--gemini-dir", geminiDir, "--settings", settings, antigravityNoTelemetry}
}

func (r AntigravitySessionRequest) validate() error {
	if !plainRunID(r.RunID) {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.RunID)
	}
	if r.Repository == "" || r.BaseRef == "" || r.HeadSHA == "" {
		return errors.New("cordon: an Antigravity session needs its repository, base ref, and head commit")
	}
	if r.Checkout == nil {
		return errors.New("cordon: an Antigravity session needs the copy of its checkout")
	}
	if r.Home == (AntigravityHome{}) {
		return errors.New("cordon: an Antigravity session needs its sign-in's home")
	}
	if !runnerio.ACPModel(r.Model) {
		return fmt.Errorf("cordon: an Antigravity session runs only a Google model, not %q", r.Model)
	}
	if !runnerio.SendableACPPrompt(r.Prompt) {
		return fmt.Errorf("cordon: an Antigravity session needs a UTF-8 prompt of at most %d bytes that is no slash command", acp.MaxPromptBytes)
	}
	return nil
}

func writeACPResult(l layout, rec acpResultRecord) error {
	rec.Version = acpResultVersion
	return writeRecord(l.acpResult, rec)
}

func readACPResult(l layout, runID string) (acpResultRecord, error) {
	var rec acpResultRecord
	if err := readRecord(l.acpResult, &rec); err != nil {
		return acpResultRecord{}, fmt.Errorf("cordon: read the session's result: %w", err)
	}
	if _, ok := acceptsRecordVersion(acpResultFormatName, rec.Version); !ok || rec.RunID != runID {
		return acpResultRecord{}, fmt.Errorf("cordon: the session result for %s is not this run's", runID)
	}
	for i, turn := range rec.Relay.Turns {
		if turn.Ordinal != i+1 || !turn.Outcome.Valid() {
			return acpResultRecord{}, fmt.Errorf("cordon: the session result for %s has a malformed turn", runID)
		}
	}
	return rec, nil
}

type acpFeed struct {
	l        layout
	runID    string
	prompt   string
	steered  bool
	cfg      acp.Config
	endGrace time.Duration

	toAgentR, fromAgentR *io.PipeReader
	toAgentW, fromAgentW *io.PipeWriter

	exited    chan struct{}
	done      chan error
	stopOnce  sync.Once
	exitOnce  sync.Once
	inputOnce sync.Once
	inputErr  error
	started   bool
	stopWatch context.CancelFunc
	unwatch   func() bool

	mu     sync.Mutex
	relay  *acp.Relay
	record acpResultRecord
}

func newACPFeed(l layout, req supervisorRequest, prompt []byte, transcript io.Writer, endGrace time.Duration) (*acpFeed, error) {
	model, steered := req.Model, true
	if req.Writer != nil {
		model, steered = req.Writer.Model, false
	}
	if !runnerio.ACPModel(model) || !runnerio.SendableACPPrompt(prompt) {
		return nil, errors.New("cordon: the session's model or prompt is not one it may send")
	}
	workspace := req.Program.Dir
	policy, err := acpPolicy(l, req)
	if err != nil {
		return nil, err
	}
	f := &acpFeed{
		l: l, runID: req.RunID, prompt: string(prompt), steered: steered, endGrace: endGrace,
		cfg:    acp.Config{Workspace: workspace, Model: model, Transcript: transcript, Policy: policy},
		exited: make(chan struct{}), done: make(chan error, 1),
		record: acpResultRecord{RunID: req.RunID},
	}
	f.toAgentR, f.toAgentW = io.Pipe()
	f.fromAgentR, f.fromAgentW = io.Pipe()
	return f, nil
}

func acpPolicy(l layout, req supervisorRequest) (acp.Policy, error) {
	if req.Writer == nil {
		return acp.NewReadOnlyPolicy(req.Program.Dir)
	}
	scope, err := readWriterScope(l, req.RunID)
	if err != nil {
		return nil, err
	}
	return acp.NewEditPolicy(req.Program.Dir, scope.refuse)
}

func (f *acpFeed) stdin() io.Reader { return f.toAgentR }

func (f *acpFeed) stdout() io.Writer { return f.fromAgentW }

func (f *acpFeed) agentEnded() {
	f.exitOnce.Do(func() {
		close(f.exited)
		go func() { _, _ = io.Copy(io.Discard, f.toAgentR) }()
	})
}

func (f *acpFeed) start(ctx context.Context, stopWatch context.CancelFunc) {
	f.started, f.stopWatch = true, stopWatch
	ran := make(chan struct{})
	f.unwatch = context.AfterFunc(ctx, func() {
		timer := time.NewTimer(f.endGrace)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ran:
		case <-f.exited:
			return
		}
		stopWatch()
	})
	go func() {
		err := f.run(ctx)
		close(ran)
		f.done <- err
	}()
}

func (f *acpFeed) stop() (acpResultRecord, error) {
	var runErr error
	f.stopOnce.Do(func() {
		f.agentEnded()
		_ = f.fromAgentW.Close()
		if f.started {
			f.unwatch()
			runErr = <-f.done
		}
		if f.relay != nil {
			<-f.relay.Done()
		}
		_ = f.toAgentR.CloseWithError(io.ErrClosedPipe)
		_ = f.cfg.Policy.Close()
		f.mu.Lock()
		if f.relay != nil {
			f.record.Relay = f.relay.Result()
			f.record.SignedOut = f.record.Relay.SignedOut()
		}
		f.mu.Unlock()
	})
	return f.record, runErr
}

func (f *acpFeed) run(ctx context.Context) error {
	relay, err := acp.Start(ctx, acp.Conn{FromAgent: f.fromAgentR, ToAgent: f.toAgentW}, f.cfg)
	f.mu.Lock()
	f.relay = relay
	f.mu.Unlock()
	var runErr error
	if err == nil && relay.Prompt(f.prompt) == nil {
		runErr = f.converse(ctx, relay)
	}
	runErr = errors.Join(runErr, f.closeInput())
	select {
	case <-f.exited:
	default:
		_ = f.toAgentW.Close()
	}
	return runErr
}

func (f *acpFeed) converse(ctx context.Context, relay *acp.Relay) error {
	tick := time.NewTicker(inputPollInterval)
	defer tick.Stop()
	accepting := f.steered
	var err error
	for {
		select {
		case <-f.exited:
			return err
		case <-relay.Done():
			return err
		case <-ctx.Done():
			f.cancel(relay)
			return err
		case <-relay.Idle():
			if relay.Running() {
				continue
			}
			if accepting {
				accepting, err = f.deliver(relay)
			}
			if !relay.Running() {
				return err
			}
		case <-tick.C:
			if accepting {
				accepting, err = f.deliver(relay)
			}
		}
		if !accepting {
			err = errors.Join(err, f.closeInput())
		}
	}
}

func (f *acpFeed) deliver(relay *acp.Relay) (bool, error) {
	if relay.Promptable() != nil {
		return false, nil
	}
	texts, err := takeWaiting(f.l, f.runID)
	if len(texts) > 0 {
		sendErr := relay.Prompt(strings.Join(texts, "\n\n"))
		if errors.Is(sendErr, acp.ErrTooManyTurns) || relay.Err() != nil {
			return false, err
		}
	}
	return err == nil, err
}

func (f *acpFeed) cancel(relay *acp.Relay) {
	defer f.stopWatch()
	_ = relay.Cancel()
	timer := time.NewTimer(f.endGrace)
	defer timer.Stop()
	for relay.Running() {
		select {
		case <-relay.Idle():
		case <-relay.Done():
			return
		case <-f.exited:
			return
		case <-timer.C:
			return
		}
	}
}

func (f *acpFeed) closeInput() error {
	if !f.steered {
		return nil
	}
	f.inputOnce.Do(func() { f.inputErr = closeInput(f.l, f.runID) })
	return f.inputErr
}
