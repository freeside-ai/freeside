package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRelayCompletesATurnAndRecordsBothDirectionsInOrder(t *testing.T) {
	t.Parallel()
	s := openSession(t)
	if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
		t.Fatal(err)
	}
	prompt := s.expect("session/prompt")
	for _, name := range []string{"session_info", "config_option", "commands", "thought", "read_call", "read_done", "usage_update", "message"} {
		s.send(s.fixture(name))
	}
	if got := s.answer(s.fixture("read_permission")); got != "allow" {
		t.Fatalf("a workspace read was answered %q, want allow", got)
	}
	s.endTurn(prompt.ID, "end_turn", true)
	turn := onlyTurn(t, s.settle(t))
	if turn.Outcome != OutcomeCompleted || turn.StopReason != "end_turn" || turn.Usage == nil || *turn.Usage.TotalTokens != 10547 {
		t.Fatalf("turn = %+v, want completed with its usage", turn)
	}
	var methods []string
	for _, r := range s.transcript.lines(t) {
		var f sentFrame
		if err := json.Unmarshal(r.Msg, &f); err != nil {
			t.Fatal(err)
		}
		methods = append(methods, r.Dir+":"+f.Method+r.Policy)
	}
	want := []string{
		"out:initialize", "in:", "out:session/new", "in:", "out:session/set_model", "in:", "out:session/prompt",
		"in:session/update", "in:session/update", "in:session/update",
		"in:session/update", "in:session/update", "in:session/update", "in:session/update", "in:session/update",
		"in:session/request_permission", "out:" + string(ReasonWorkspaceRead), "in:",
	}
	if !slices.Equal(methods, want) {
		t.Fatalf("transcript = %q\nwant %q", methods, want)
	}
}

func TestRelayReportsARefusedEditAsRefusedThoughTheTurnEndsQuietly(t *testing.T) {
	t.Parallel()
	s := openSession(t)
	if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
		t.Fatal(err)
	}
	prompt := s.expect("session/prompt")
	s.send(s.fixture("edit_call"))
	if got := s.answer(s.fixture("edit_permission")); got != "deny" {
		t.Fatalf("an edit was answered %q, want deny", got)
	}
	s.send(s.fixture("edit_denied"))
	s.endTurn(prompt.ID, "end_turn", false)
	if turn := onlyTurn(t, s.settle(t)); turn.Outcome != OutcomeRefused {
		t.Fatalf("turn = %+v, want refused", turn)
	}
}

func TestRelaySteerSupersedesTheRunningTurnAndCreditsItNothing(t *testing.T) {
	t.Parallel()
	for name, lateFirst := range map[string]bool{"in order": false, "replies swapped": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openSession(t)
			if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
				t.Fatal(err)
			}
			first := s.expect("session/prompt")
			s.send(s.fixture("thought"))
			if err := s.relay.Prompt("Also say which file the change touches."); err != nil {
				t.Fatal(err)
			}
			steer := s.expect("session/prompt")
			if got := s.relay.Result().Turns[0]; got.Outcome != OutcomeSuperseded {
				t.Fatalf("the first turn reads %+v once the steer is sent, want superseded", got)
			}
			if lateFirst {
				s.send(s.fixture("message"))
				s.endTurn(steer.ID, "end_turn", true)
				s.endTurn(first.ID, "end_turn", true)
			} else {
				s.endTurn(first.ID, "end_turn", true)
				s.send(s.fixture("message"))
				s.endTurn(steer.ID, "end_turn", true)
			}
			res := s.hangUp(t)
			if len(res.Turns) != 2 {
				t.Fatalf("turns = %+v", res.Turns)
			}
			if got := res.Turns[0]; got.Outcome != OutcomeSuperseded || got.Usage != nil || got.StopReason != "" {
				t.Errorf("first turn = %+v, want superseded with no usage", got)
			}
			if got := res.Turns[1]; got.Outcome != OutcomeCompleted || got.Usage == nil {
				t.Errorf("steer = %+v, want completed with usage", got)
			}
		})
	}
}

func TestRelayKeepsAViolationWhenASteerSupersedesItsTurn(t *testing.T) {
	t.Parallel()
	s := openSession(t)
	if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
		t.Fatal(err)
	}
	first := s.expect("session/prompt")
	s.send(s.fixture("edit_call"))
	if got := s.answer(s.fixture("edit_permission")); got != "deny" {
		t.Fatalf("an edit was answered %q, want deny", got)
	}
	s.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-edit-1","status":"completed"}}}`)
	if got := s.answer(s.fixture("read_permission")); got != "allow" {
		t.Fatalf("a workspace read was answered %q, want allow", got)
	}
	if err := s.relay.Prompt("Steer."); err != nil {
		t.Fatal(err)
	}
	steer := s.expect("session/prompt")
	s.endTurn(first.ID, "cancelled", false)
	s.endTurn(steer.ID, "end_turn", false)
	res := s.hangUp(t)
	if got := res.Turns[0]; got.Outcome != OutcomeFailed || got.Detail != DetailRefusedCallRan {
		t.Fatalf("the superseded turn = %+v, want failed: %s", got, DetailRefusedCallRan)
	}
}

func TestRelayRefusalDuringASupersededReplyTaintsTheNewTurn(t *testing.T) {
	t.Parallel()
	s := openSession(t)
	if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
		t.Fatal(err)
	}
	first := s.expect("session/prompt")
	if err := s.relay.Prompt("Also say which file the change touches."); err != nil {
		t.Fatal(err)
	}
	steer := s.expect("session/prompt")
	if got := s.answer(s.fixture("edit_permission")); got != "deny" {
		t.Fatalf("answered %q", got)
	}
	s.endTurn(first.ID, "end_turn", false)
	s.endTurn(steer.ID, "end_turn", false)
	if got := s.settle(t).Turns[1]; got.Outcome != OutcomeRefused {
		t.Fatalf("steer = %+v, want refused", got)
	}
}

func TestRelayReportsCancellationOnlyWhenItAskedForIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cancel, refuse bool
		want           Outcome
	}{
		"asked":                {true, false, OutcomeCancelled},
		"unasked":              {false, false, OutcomeFailed},
		"after a refused call": {false, true, OutcomeRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openSession(t)
			if err := s.relay.Prompt("List every file in the repository."); err != nil {
				t.Fatal(err)
			}
			prompt := s.expect("session/prompt")
			s.send(s.fixture("find_call"))
			if tc.refuse {
				s.answer(s.fixture("edit_permission"))
			}
			if tc.cancel {
				if err := s.relay.Cancel(); err != nil {
					t.Fatal(err)
				}
				if got := s.expect("session/cancel"); !strings.Contains(string(got.Params), fixtureSession) || got.ID != nil {
					t.Fatalf("cancel = %+v, want a notification naming the session", got)
				}
			}
			s.endTurn(prompt.ID, "cancelled", false)
			if turn := onlyTurn(t, s.settle(t)); turn.Outcome != tc.want {
				t.Fatalf("turn = %+v, want %s", turn, tc.want)
			}
		})
	}
}

func TestRelayReportsATurnLostWhenTheAgentEndsFirst(t *testing.T) {
	t.Parallel()
	for name, cancel := range map[string]bool{"running": false, "after a cancel": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openSession(t)
			if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
				t.Fatal(err)
			}
			s.expect("session/prompt")
			if cancel {
				if err := s.relay.Cancel(); err != nil {
					t.Fatal(err)
				}
				s.expect("session/cancel")
			}
			res := s.hangUp(t)
			if turn := onlyTurn(t, res); turn.Outcome != OutcomeLost || res.Failure != "" {
				t.Fatalf("result = %+v, want the turn lost", res)
			}
			if err := s.relay.Prompt("again"); !errors.Is(err, ErrAgentEnded) {
				t.Fatalf("a prompt after the end = %v", err)
			}
		})
	}
}

func TestRelayFailsATurnWhoseCallsRanAgainstTheAnswers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		frames []string
		detail string
	}{
		"a refused edit completes": {
			[]string{"edit_call", "edit_permission", "@call-edit-1"}, DetailRefusedCallRan,
		},
		"an edit completes unasked": {
			[]string{"edit_call", "@call-edit-1"}, DetailUnapprovedCall,
		},
		"a read outside the workspace completes unasked": {
			[]string{toolCall("call-out", "read", "read_file", "/etc/hosts"), "@call-out"}, DetailUnapprovedCall,
		},
		"a fetch completes unasked": {
			[]string{toolCall("call-fetch", "fetch", "read_url", ""), "@call-fetch"}, DetailUnapprovedCall,
		},
		"a call of no kind completes unasked": {
			[]string{toolCall("call-other", "", "", ""), "@call-other"}, DetailUnapprovedCall,
		},
		"an allowed read completes naming another file": {
			[]string{"read_permission", toolCall("call-read-2", "read", "read_file", "/etc/hosts"), "@call-read-2"},
			DetailUnapprovedCall,
		},
		"an allowed read had named another file": {
			[]string{toolCall("call-read-2", "read", "read_file", "/etc/hosts"), "read_permission", "@call-read-2"},
			DetailUnapprovedCall,
		},
		"a command completes relabelled as a thought": {
			[]string{
				toolCall("call-run", "execute", "run_command", ""),
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
					`{"sessionUpdate":"tool_call_update","toolCallId":"call-run","kind":"think","status":"completed"}}}`,
			},
			DetailUnapprovedCall,
		},
		"an allowed read completes as another kind": {
			[]string{
				"read_permission",
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
					`{"sessionUpdate":"tool_call_update","toolCallId":"call-read-2","kind":"think"}}}`,
				"@call-read-2",
			},
			DetailUnapprovedCall,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openSession(t)
			if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
				t.Fatal(err)
			}
			prompt := s.expect("session/prompt")
			for _, f := range tc.frames {
				switch {
				case strings.HasPrefix(f, "@"):
					s.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
						`{"sessionUpdate":"tool_call_update","toolCallId":"` + f[1:] + `","status":"completed"}}}`)
				case strings.HasSuffix(f, "_permission"):
					s.answer(s.fixture(f))
				case strings.HasPrefix(f, "{"):
					s.send(f)
				default:
					s.send(s.fixture(f))
				}
			}
			s.endTurn(prompt.ID, "end_turn", false)
			if turn := onlyTurn(t, s.settle(t)); turn.Outcome != OutcomeFailed || turn.Detail != tc.detail {
				t.Fatalf("turn = %+v, want failed: %s", turn, tc.detail)
			}
		})
	}
}

func toolCall(id, kind, name, path string) string {
	update := map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "status": "in_progress"}
	if kind != "" {
		update["kind"] = kind
	}
	if name != "" {
		update["name"] = name
	}
	if path != "" {
		update["locations"] = []map[string]string{{"path": path}}
		update["rawInput"] = map[string]string{"file_path": path}
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{"sessionId": "sess-1", "update": update},
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func TestRelayFailsWhenACallRunsOutsideAnyTurn(t *testing.T) {
	t.Parallel()
	s := openSession(t)
	s.send(toolCall("call-late", "execute", "run_command", ""))
	s.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-late","status":"completed"}}}`)
	if res := s.hangUp(t); !strings.HasPrefix(res.Failure, ErrProtocol.Error()) {
		t.Fatalf("failure = %q, want a protocol failure", res.Failure)
	}
}

func TestRelayOtherStopReasonsAndErrorsFailTheTurn(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]func(*session, json.RawMessage){
		"max tokens": func(s *session, id json.RawMessage) { s.endTurn(id, "max_tokens", false) },
		"an error":   func(s *session, id json.RawMessage) { s.replyError(id, -32603) },
		"signed out": func(s *session, id json.RawMessage) { s.replyError(id, codeUnauthenticated) },
		"negative usage": func(s *session, id json.RawMessage) {
			s.reply(id, `{"stopReason":"end_turn","usage":{"totalTokens":-1}}`)
		},
		"no stop reason":    func(s *session, id json.RawMessage) { s.reply(id, `{}`) },
		"a non-string stop": func(s *session, id json.RawMessage) { s.reply(id, `{"stopReason":1}`) },
		"an unknown stop": func(s *session, id json.RawMessage) {
			s.endTurn(id, strings.Repeat("ab", 4096), false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openSession(t)
			if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
				t.Fatal(err)
			}
			reply(s, s.expect("session/prompt").ID)
			res := s.settle(t)
			turn := onlyTurn(t, res)
			if turn.Outcome != OutcomeFailed || res.SignedOut() != (name == "signed out") {
				t.Fatalf("turn = %+v, signed out %v; want failed", turn, res.SignedOut())
			}
			if turn.StopReason != "" && !slices.Contains(append(stopReasons, otherStopReason), turn.StopReason) {
				t.Fatalf("recorded stop reason %q is not one the relay knows", turn.StopReason)
			}
		})
	}
}

func TestRelayNeverSendsASlashCommand(t *testing.T) {
	t.Parallel()
	s := openSession(t)
	if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
		t.Fatal(err)
	}
	prompt := s.expect("session/prompt")
	for _, text := range []string{"/usage", "  \n/credits"} {
		if err := s.relay.Prompt(text); !errors.Is(err, ErrSlashCommand) {
			t.Fatalf("Prompt(%q) = %v, want it refused", text, err)
		}
	}
	if !s.relay.Running() {
		t.Fatal("a refused steer hid the running turn")
	}
	if got := s.answer(s.fixture("edit_permission")); got != "deny" {
		t.Fatalf("an edit was answered %q, want deny", got)
	}
	s.endTurn(prompt.ID, "end_turn", false)
	res := s.hangUp(t)
	if got := res.Turns[0]; got.Outcome != OutcomeRefused {
		t.Fatalf("the running turn after a refused steer = %+v, want refused", got)
	}
	for _, got := range res.Turns[1:] {
		if got.Outcome != OutcomeFailed || got.Detail != DetailSlashCommand {
			t.Fatalf("slash turn = %+v", got)
		}
	}
	for _, r := range s.transcript.lines(t) {
		if strings.Contains(string(r.Msg), "/usage") || strings.Contains(string(r.Msg), "/credits") {
			t.Fatalf("the transcript holds a slash command: %s", r.Msg)
		}
	}
}

func TestRelayStartReportsTheAgentsRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		script func(*peer)
		want   error
	}{
		"signed out": {func(p *peer) {
			p.reply(p.expect("initialize").ID, `{"protocolVersion":1}`)
			p.replyError(p.expect("session/new").ID, codeUnauthenticated)
		}, ErrSignedOut},
		"another session error": {func(p *peer) {
			p.reply(p.expect("initialize").ID, `{"protocolVersion":1}`)
			p.replyError(p.expect("session/new").ID, -32603)
		}, ErrSession},
		"an unknown model": {func(p *peer) {
			p.reply(p.expect("initialize").ID, `{"protocolVersion":1}`)
			p.reply(p.expect("session/new").ID, `{"sessionId":"sess-1"}`)
			p.replyError(p.expect("session/set_model").ID, codeInvalidParams)
		}, ErrModel},
		"another protocol version": {func(p *peer) {
			p.reply(p.expect("initialize").ID, `{"protocolVersion":2}`)
		}, ErrProtocol},
		"a session with no id": {func(p *peer) {
			p.reply(p.expect("initialize").ID, `{"protocolVersion":1}`)
			p.reply(p.expect("session/new").ID, `{"sessionId":""}`)
		}, ErrProtocol},
		"an agent that exits": {func(p *peer) {
			p.expect("initialize")
			_ = p.to.Close()
		}, ErrAgentEnded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, started := startSession(t)
			tc.script(s.peer)
			if err := <-started; !errors.Is(err, tc.want) {
				t.Fatalf("Start = %v, want %v", err, tc.want)
			}
			if err := s.relay.Prompt("Fix the bug in stats.py."); err == nil {
				t.Fatal("a prompt went out after Start failed")
			}
		})
	}
}

func TestRelayFailsClosedOnFramesItCannotTrust(t *testing.T) {
	t.Parallel()
	for name, frame := range map[string]string{
		"not JSON":               `{"jsonrpc":"2.0",`,
		"two values":             `{"jsonrpc":"2.0","method":"x"} {}`,
		"another version":        `{"jsonrpc":"1.0","method":"session/update","params":{}}`,
		"a repeated member":      `{"jsonrpc":"2.0","method":"session/update","method":"session/request_permission","params":{}}`,
		"a repeated nested key":  `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","sessionId":"other","update":{"sessionUpdate":"x"}}}`,
		"an object id":           `{"jsonrpc":"2.0","id":{"n":4},"result":{}}`,
		"a fractional id":        `{"jsonrpc":"2.0","id":4.0,"result":{}}`,
		"an unknown response":    `{"jsonrpc":"2.0","id":99,"result":{}}`,
		"a string response id":   `{"jsonrpc":"2.0","id":"4","result":{"stopReason":"end_turn"}}`,
		"a result and an error":  `{"jsonrpc":"2.0","id":4,"result":{},"error":{"code":1,"message":"x"}}`,
		"an unknown member":      `{"jsonrpc":"2.0","method":"session/update","params":{},"extra":1}`,
		"another session":        `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-2","update":{"sessionUpdate":"agent_message_chunk"}}}`,
		"a malformed update":     `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":{"sessionUpdate":"tool_call","status":"completed"}}}`,
		"invalid UTF-8":          "{\"jsonrpc\":\"2.0\",\"method\":\"x\xff\"}",
		"an oversized frame":     `{"jsonrpc":"2.0","method":"session/update","params":{"pad":"` + strings.Repeat("a", MaxFrameBytes) + `"}}`,
		"a permission elsewhere": `{"jsonrpc":"2.0","id":7,"method":"session/request_permission","params":{"sessionId":"sess-9","options":[{"optionId":"deny","name":"Deny","kind":"reject_once"}],"toolCall":{"toolCallId":"c","kind":"read","name":"read_file"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openSession(t)
			if err := s.relay.Prompt("Fix the bug in stats.py."); err != nil {
				t.Fatal(err)
			}
			prompt := s.expect("session/prompt")
			s.send(frame)
			if strings.Contains(name, "permission") {
				s.recv()
			}
			s.send(s.fixture("message"))
			s.endTurn(prompt.ID, "end_turn", false)
			res := s.hangUp(t)
			if turn := onlyTurn(t, res); turn.Outcome != OutcomeFailed || turn.Detail != DetailRelayFailed {
				t.Fatalf("turn = %+v, want failed", turn)
			}
			if !strings.HasPrefix(res.Failure, ErrProtocol.Error()) || strings.Contains(res.Failure, "sess-") || len(res.Failure) > 200 {
				t.Fatalf("failure = %q, want a fixed protocol reason", res.Failure)
			}
		})
	}
}

func TestRelayFailsWhenItsAgentOrTranscriptCannotBeWritten(t *testing.T) {
	t.Parallel()
	t.Run("the agent's input", func(t *testing.T) {
		t.Parallel()
		s := openSession(t)
		_ = s.toAgent.CloseWithError(io.ErrClosedPipe)
		if err := s.relay.Prompt("Fix the bug in stats.py."); err == nil {
			t.Fatal("a prompt to a closed agent succeeded")
		}
		if res := s.hangUp(t); onlyTurn(t, res).Outcome != OutcomeFailed || res.Failure == "" {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("the transcript", func(t *testing.T) {
		t.Parallel()
		s := openSession(t)
		s.transcript.mu.Lock()
		s.transcript.err = io.ErrShortWrite
		s.transcript.mu.Unlock()
		if err := s.relay.Prompt("Fix the bug in stats.py."); !errors.Is(err, ErrTranscript) {
			t.Fatalf("Prompt = %v, want the transcript's failure", err)
		}
	})
}

func TestRelayStartReturnsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	dir := workspace(t)
	policy, err := NewReadOnlyPolicy(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = policy.Close() }()
	p := newPeer(t, dir)
	p.listen()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := Start(ctx, p.conn(), Config{Workspace: dir, Model: fixtureModel, Transcript: &syncBuffer{}, Policy: policy}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Start against a silent agent = %v", err)
	}
}

func TestRelayRejectsARepeatedCallAndCancelsAnotherSessionsRequest(t *testing.T) {
	t.Parallel()
	s := openSession(t)
	if err := s.relay.Prompt("Read stats.py."); err != nil {
		t.Fatal(err)
	}
	s.expect("session/prompt")
	read := s.fixture("read_permission")
	if got := s.answer(read); got != "allow" {
		t.Fatalf("the first ask was answered %q, want allow", got)
	}
	if got := s.answer(strings.Replace(read, `"perm-read"`, `"perm-again"`, 1)); got != "deny" {
		t.Fatalf("a repeated call id was answered %q, want deny", got)
	}
	other := strings.Replace(strings.Replace(read, `"sess-1"`, `"sess-2"`, 1), `"perm-read"`, `"perm-other"`, 1)
	if got := s.answer(other); got != "cancelled" {
		t.Fatalf("another session's request was answered %q, want cancelled", got)
	}
	res := s.hangUp(t)
	if !strings.HasPrefix(res.Failure, ErrProtocol.Error()) {
		t.Fatalf("failure = %q, want a protocol failure", res.Failure)
	}
	var reasons []string
	for _, r := range s.transcript.lines(t) {
		if r.Policy != "" {
			reasons = append(reasons, r.Policy)
		}
	}
	want := []string{string(ReasonWorkspaceRead), string(ReasonRepeatedCall), string(ReasonOtherSession)}
	if !slices.Equal(reasons, want) {
		t.Fatalf("recorded reasons = %q, want %q", reasons, want)
	}
}

func TestRelayKeepsEveryRecordWithinItsCap(t *testing.T) {
	t.Parallel()
	s := openSession(t)
	if Sendable(strings.Repeat("\x01", MaxPromptBytes/4)) {
		t.Fatal("a prompt whose encoding exceeds the cap was sendable")
	}
	if err := s.relay.Prompt(strings.Repeat("<", MaxPromptBytes)); err != nil {
		t.Fatal(err)
	}
	prompt := s.expect("session/prompt")
	head := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"`
	tail := `"}}}}`
	s.send(head + strings.Repeat("&", MaxFrameBytes-len(head)-len(tail)-1) + tail)
	s.endTurn(prompt.ID, "end_turn", false)
	if turn := onlyTurn(t, s.settle(t)); turn.Outcome != OutcomeCompleted {
		t.Fatalf("turn = %+v, want the largest frames carried", turn)
	}
	s.transcript.mu.Lock()
	defer s.transcript.mu.Unlock()
	longest := 0
	for line := range bytes.Lines(s.transcript.buf.Bytes()) {
		longest = max(longest, len(line))
	}
	if longest < MaxPromptBytes || longest > MaxRecordBytes {
		t.Fatalf("the longest record is %d bytes, want the largest frames within %d", longest, MaxRecordBytes)
	}
}
