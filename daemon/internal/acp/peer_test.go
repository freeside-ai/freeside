package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fixtureSession = "sess-1"
	fixtureModel   = "gemini-4-neon-high"
	waitLimit      = 5 * time.Second
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	err error
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return 0, b.err
	}
	return b.buf.Write(p)
}

func (b *syncBuffer) lines(t *testing.T) []record {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []record
	for line := range bytes.Lines(b.buf.Bytes()) {
		var r record
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("transcript line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

type sentFrame struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type peer struct {
	t         *testing.T
	from      *bufio.Reader
	to        *io.PipeWriter
	fromAgent *io.PipeReader
	toAgent   *io.PipeReader
	fixtures  map[string]json.RawMessage
	workspace string
	relayIn   *io.PipeWriter
	frames    chan []byte
}

func newPeer(t *testing.T, workspace string) *peer {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "spike-item14.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixtures := map[string]json.RawMessage{}
	if err := json.Unmarshal(body, &fixtures); err != nil {
		t.Fatal(err)
	}
	fromAgent, to := io.Pipe()
	toAgent, fromRelay := io.Pipe()
	p := &peer{t: t, from: bufio.NewReader(toAgent), to: to, fromAgent: fromAgent, toAgent: toAgent, fixtures: fixtures, workspace: workspace}
	t.Cleanup(func() {
		_ = to.Close()
		_ = toAgent.Close()
		_ = fromRelay.Close()
	})
	p.relayIn = fromRelay
	p.frames = make(chan []byte, 256)
	return p
}

func (p *peer) conn() Conn { return Conn{FromAgent: p.fromAgent, ToAgent: p.relayIn} }

func (p *peer) fixture(name string) string {
	p.t.Helper()
	raw, ok := p.fixtures[name]
	if !ok {
		p.t.Fatalf("no fixture %q", name)
	}
	return strings.ReplaceAll(string(raw), "WORKSPACE", p.workspace)
}

func (p *peer) listen() {
	go func() {
		defer close(p.frames)
		for {
			line, err := p.from.ReadBytes('\n')
			if err != nil {
				return
			}
			p.frames <- line
		}
	}()
}

func (p *peer) recv() sentFrame {
	p.t.Helper()
	select {
	case line, ok := <-p.frames:
		if !ok {
			p.t.Fatal("the relay closed its output")
		}
		var f sentFrame
		if err := json.Unmarshal(line, &f); err != nil {
			p.t.Fatalf("the relay sent %q: %v", line, err)
		}
		return f
	case <-time.After(waitLimit):
		p.t.Fatal("the relay sent nothing")
		return sentFrame{}
	}
}

func (p *peer) expect(method string) sentFrame {
	p.t.Helper()
	f := p.recv()
	if f.Method != method {
		p.t.Fatalf("the relay sent %q, want %q", f.Method, method)
	}
	return f
}

func (p *peer) send(frame string) {
	p.t.Helper()
	if _, err := io.WriteString(p.to, frame+"\n"); err != nil {
		p.t.Fatalf("send %q: %v", frame, err)
	}
}

func (p *peer) reply(id json.RawMessage, result string) {
	p.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result))
}

func (p *peer) replyError(id json.RawMessage, code int) {
	p.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":"synthetic"}}`, id, code))
}

func (p *peer) endTurn(id json.RawMessage, stopReason string, withUsage bool) {
	result := fmt.Sprintf(`{"stopReason":%q}`, stopReason)
	if withUsage {
		result = fmt.Sprintf(`{"stopReason":%q,"usage":%s}`, stopReason, p.fixture("usage"))
	}
	p.reply(id, result)
}

func (p *peer) handshake() {
	p.t.Helper()
	init := p.expect("initialize")
	p.reply(init.ID, `{"protocolVersion":1,"agentCapabilities":{"auth":{"logout":{}}}}`)
	opened := p.expect("session/new")
	var params struct {
		Cwd        string `json:"cwd"`
		MCPServers []any  `json:"mcpServers"`
	}
	if err := json.Unmarshal(opened.Params, &params); err != nil || params.Cwd != p.workspace || params.MCPServers == nil || len(params.MCPServers) != 0 {
		p.t.Fatalf("session/new params %s", opened.Params)
	}
	p.reply(opened.ID, `{"sessionId":"`+fixtureSession+`","models":{"currentModelId":"gemini-4-neon-high"}}`)
	set := p.expect("session/set_model")
	if !strings.Contains(string(set.Params), `"modelId":"`+fixtureModel+`"`) {
		p.t.Fatalf("set_model params %s", set.Params)
	}
	p.reply(set.ID, `{}`)
}

func (p *peer) answer(request string) string {
	p.t.Helper()
	p.send(request)
	got := p.recv()
	var outcome struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if got.Method != "" || json.Unmarshal(got.Result, &outcome) != nil {
		p.t.Fatalf("the relay answered %+v", got)
	}
	if outcome.Outcome.Outcome == "cancelled" {
		return "cancelled"
	}
	return outcome.Outcome.OptionID
}

type session struct {
	*peer
	relay      *Relay
	transcript *syncBuffer
	workspace  string
}

func workspace(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stats.py"), []byte("def mean(xs):\n    return sum(xs) / len(xs) + 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func openSession(t *testing.T) *session {
	t.Helper()
	s, started := startSession(t)
	s.handshake()
	if err := <-started; err != nil {
		t.Fatalf("Start = %v", err)
	}
	return s
}

func startSession(t *testing.T) (*session, <-chan error) {
	t.Helper()
	dir := workspace(t)
	policy, err := NewReadOnlyPolicy(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = policy.Close() })
	return startSessionUnder(t, dir, policy)
}

func startSessionUnder(t *testing.T, dir string, policy Policy) (*session, <-chan error) {
	t.Helper()
	p := newPeer(t, dir)
	p.listen()
	s := &session{peer: p, transcript: &syncBuffer{}, workspace: dir}
	started := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
		defer cancel()
		r, err := Start(ctx, p.conn(), Config{Workspace: dir, Model: fixtureModel, Transcript: s.transcript, Policy: policy})
		s.relay = r
		started <- err
	}()
	return s, started
}

func (s *session) settle(t *testing.T) Result {
	t.Helper()
	deadline := time.After(waitLimit)
	for s.relay.Running() {
		select {
		case <-s.relay.Idle():
		case <-deadline:
			t.Fatal("the relay never settled")
		}
	}
	return s.relay.Result()
}

func (s *session) hangUp(t *testing.T) Result {
	t.Helper()
	_ = s.to.Close()
	select {
	case <-s.relay.Done():
	case <-time.After(waitLimit):
		t.Fatal("the relay did not see the agent end")
	}
	return s.relay.Result()
}

func onlyTurn(t *testing.T, res Result) TurnResult {
	t.Helper()
	if len(res.Turns) != 1 {
		t.Fatalf("turns = %+v, want one", res.Turns)
	}
	return res.Turns[0]
}
