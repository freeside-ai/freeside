package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type Outcome string

const (
	OutcomeCompleted  Outcome = "completed"
	OutcomeRefused    Outcome = "refused"
	OutcomeSuperseded Outcome = "superseded"
	OutcomeCancelled  Outcome = "cancelled"
	OutcomeFailed     Outcome = "failed"
	OutcomeLost       Outcome = "lost"
)

var AllOutcomes = []Outcome{
	OutcomeCompleted, OutcomeRefused, OutcomeSuperseded, OutcomeCancelled, OutcomeFailed, OutcomeLost,
}

func (o Outcome) Valid() bool {
	switch o {
	case OutcomeCompleted, OutcomeRefused, OutcomeSuperseded, OutcomeCancelled, OutcomeFailed, OutcomeLost:
		return true
	default:
		return false
	}
}

const (
	DetailPromptError    = "the agent answered the prompt with an error"
	DetailSignedOut      = "the agent answered the prompt as signed out"
	DetailStopReason     = "the turn stopped before it finished"
	DetailUnaskedCancel  = "the agent reported a cancellation nobody asked for"
	DetailRefusedCallRan = "a call the relay refused reported completion"
	DetailUnapprovedCall = "a call completed that no answer allowed and the policy would not allow"
	DetailSlashCommand   = "the text is a slash command, so it was not sent"
	DetailUnsendableText = "the text is empty, too long, not UTF-8, or holds a NUL, so it was not sent"
	DetailRelayFailed    = "the relay failed before the turn ended"
	DetailAgentEnded     = "the agent ended before the turn did"
)

var (
	ErrSignedOut    = errors.New("acp: the agent is not signed in")
	ErrSession      = errors.New("acp: the agent refused to open a session")
	ErrModel        = errors.New("acp: the agent refused the model")
	ErrSlashCommand = errors.New("acp: a prompt may not be a slash command")
	ErrTooManyTurns = errors.New("acp: the session has had as many turns as it may")
	ErrAgentEnded   = errors.New("acp: the agent's output ended")
)

const (
	protocolVersion = 1
	promptMethod    = "session/prompt"
	MaxTurns        = 64
	MaxPromptBytes  = 512 << 10
)

type Usage struct {
	InputTokens       *int64 `json:"inputTokens,omitempty"`
	OutputTokens      *int64 `json:"outputTokens,omitempty"`
	CachedReadTokens  *int64 `json:"cachedReadTokens,omitempty"`
	CachedWriteTokens *int64 `json:"cachedWriteTokens,omitempty"`
	ThoughtTokens     *int64 `json:"thoughtTokens,omitempty"`
	TotalTokens       *int64 `json:"totalTokens,omitempty"`
}

func (u Usage) valid() bool {
	for _, n := range []*int64{u.InputTokens, u.OutputTokens, u.CachedReadTokens, u.CachedWriteTokens, u.ThoughtTokens, u.TotalTokens} {
		if n != nil && *n < 0 {
			return false
		}
	}
	return true
}

type TurnResult struct {
	Ordinal    int     `json:"ordinal"`
	Outcome    Outcome `json:"outcome"`
	StopReason string  `json:"stop_reason,omitempty"`
	Usage      *Usage  `json:"usage,omitempty"`
	Detail     string  `json:"detail,omitempty"`
}

type Result struct {
	Turns   []TurnResult `json:"turns"`
	Failure string       `json:"failure,omitempty"`
}

type Conn struct {
	FromAgent io.Reader
	ToAgent   io.Writer
}

type Config struct {
	Workspace  string
	Model      string
	Transcript io.Writer
	Policy     Policy
}

type turn struct {
	result          TurnResult
	final           bool
	refused         bool
	violation       string
	cancelRequested bool
}

type Relay struct {
	wire   *wire
	lines  *lineReader
	policy Policy

	mu      sync.Mutex
	nextID  int64
	pending map[int64]func(inbound)
	session string
	turns   []*turn
	asked   map[string]bool
	refused map[string]bool
	allowed map[string]*ToolCall
	calls   map[string]*ToolCall
	judged  map[string]bool
	failure error
	ended   bool
	done    chan struct{}
	idle    chan struct{}
}

func Start(ctx context.Context, conn Conn, cfg Config) (*Relay, error) {
	if cfg.Policy == nil || cfg.Transcript == nil || cfg.Model == "" || cfg.Workspace == "" {
		return nil, errors.New("acp: the relay needs a policy, a transcript, a model, and a workspace")
	}
	r := &Relay{
		wire:  &wire{agent: conn.ToAgent, transcript: cfg.Transcript},
		lines: newLineReader(conn.FromAgent), policy: cfg.Policy,
		pending: map[int64]func(inbound){}, asked: map[string]bool{}, refused: map[string]bool{},
		allowed: map[string]*ToolCall{}, calls: map[string]*ToolCall{}, judged: map[string]bool{},
		done: make(chan struct{}), idle: make(chan struct{}, 1),
	}
	go r.read()
	if err := r.open(ctx, cfg); err != nil {
		return r, err
	}
	return r, nil
}

func (r *Relay) open(ctx context.Context, cfg Config) error {
	init, err := r.call(ctx, "initialize", map[string]any{
		"protocolVersion":    protocolVersion,
		"clientCapabilities": map[string]any{"fs": map[string]bool{"readTextFile": false, "writeTextFile": false}, "terminal": false},
		"clientInfo":         map[string]string{"name": "freeside", "version": "1"},
	})
	if err != nil {
		return err
	}
	var agreed struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if init.frame.Error != nil || decodeLoose(init.frame.Result, &agreed) != nil || agreed.ProtocolVersion != protocolVersion {
		return r.fail(protocolError("the agent did not agree to protocol version 1"))
	}
	opened, err := r.callThen(ctx, "session/new", map[string]any{"cwd": cfg.Workspace, "mcpServers": []any{}}, r.adoptSession)
	if err != nil {
		return err
	}
	if e := opened.frame.Error; e != nil {
		if e.Code == codeUnauthenticated {
			return r.fail(ErrSignedOut)
		}
		return r.fail(ErrSession)
	}
	r.mu.Lock()
	session := r.session
	r.mu.Unlock()
	if session == "" {
		return r.fail(protocolError("the new session has no id"))
	}
	set, err := r.call(ctx, "session/set_model", map[string]string{"sessionId": session, "modelId": cfg.Model})
	if err != nil {
		return err
	}
	if set.frame.Error != nil {
		return r.fail(ErrModel)
	}
	return nil
}

func decodeLoose(raw json.RawMessage, dst any) error {
	return strictjson.DecodeAllowingUnknownFields(raw, dst, strictjson.RejectInvalidUTF8, strictjson.Limit(MaxFrameBytes))
}

func (r *Relay) adoptSession(in inbound) {
	var session struct {
		SessionID string `json:"sessionId"`
	}
	if in.frame.Error == nil && decodeLoose(in.frame.Result, &session) == nil && plainID(session.SessionID) {
		r.mu.Lock()
		r.session = session.SessionID
		r.mu.Unlock()
	}
}

func (r *Relay) call(ctx context.Context, method string, params any) (inbound, error) {
	return r.callThen(ctx, method, params, func(inbound) {})
}

func (r *Relay) callThen(ctx context.Context, method string, params any, then func(inbound)) (inbound, error) {
	answered := make(chan inbound, 1)
	r.mu.Lock()
	if r.failure != nil || r.ended {
		err := r.stopped()
		r.mu.Unlock()
		return inbound{}, err
	}
	r.nextID++
	id := r.nextID
	r.pending[id] = func(in inbound) {
		then(in)
		answered <- in
	}
	r.mu.Unlock()
	if err := r.wire.send(request{JSONRPC: jsonRPCVersion, ID: id, Method: method, Params: params}, ""); err != nil {
		return inbound{}, r.fail(err)
	}
	select {
	case in := <-answered:
		return in, nil
	case <-r.done:
		select {
		case in := <-answered:
			return in, nil
		default:
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		return inbound{}, r.stopped()
	case <-ctx.Done():
		return inbound{}, ctx.Err()
	}
}

func (r *Relay) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failure != nil || r.ended {
		return r.stopped()
	}
	return nil
}

func (r *Relay) Promptable() error {
	if err := r.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.turns) >= MaxTurns {
		return ErrTooManyTurns
	}
	return nil
}

func (r *Relay) stopped() error {
	if r.failure != nil {
		return r.failure
	}
	return ErrAgentEnded
}

func Sendable(text string) bool {
	if text == "" || len(text) > MaxPromptBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return false
	}
	encoded, err := encode(text)
	return err == nil && len(encoded)-len(`""`) <= MaxPromptBytes
}

func IsSlashCommand(text string) bool {
	return strings.HasPrefix(strings.TrimLeftFunc(text, unicode.IsSpace), "/")
}

func (r *Relay) Prompt(text string) error {
	r.mu.Lock()
	switch {
	case r.failure != nil || r.ended:
		err := r.stopped()
		r.mu.Unlock()
		return err
	case r.session == "":
		r.mu.Unlock()
		return errors.New("acp: no session is open")
	case len(r.turns) >= MaxTurns:
		r.mu.Unlock()
		return ErrTooManyTurns
	}
	t := &turn{result: TurnResult{Ordinal: len(r.turns) + 1}}
	r.turns = append(r.turns, t)
	if !Sendable(text) {
		t.finish(OutcomeFailed, DetailUnsendableText)
		r.mu.Unlock()
		return fmt.Errorf("acp: a prompt must be UTF-8 text of 1 to %d bytes with no NUL", MaxPromptBytes)
	}
	if IsSlashCommand(text) {
		t.finish(OutcomeFailed, DetailSlashCommand)
		r.mu.Unlock()
		return ErrSlashCommand
	}
	for _, earlier := range r.turns[:len(r.turns)-1] {
		switch {
		case earlier.final:
		case earlier.violation != "":
			earlier.finish(OutcomeFailed, earlier.violation)
		default:
			earlier.finish(OutcomeSuperseded, "")
		}
	}
	r.nextID++
	id := r.nextID
	r.pending[id] = func(in inbound) { r.finishTurn(t, in) }
	session := r.session
	r.mu.Unlock()
	params := map[string]any{"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": text}}}
	if err := r.wire.send(request{JSONRPC: jsonRPCVersion, ID: id, Method: promptMethod, Params: params}, ""); err != nil {
		return r.fail(err)
	}
	return nil
}

func (r *Relay) Cancel() error {
	r.mu.Lock()
	cur := r.current()
	if cur == nil || r.failure != nil || r.ended {
		r.mu.Unlock()
		return nil
	}
	cur.cancelRequested = true
	session := r.session
	r.mu.Unlock()
	if err := r.wire.send(notification{JSONRPC: jsonRPCVersion, Method: "session/cancel", Params: map[string]string{"sessionId": session}}, ""); err != nil {
		return r.fail(err)
	}
	return nil
}

func (r *Relay) Idle() <-chan struct{} { return r.idle }

func (r *Relay) Done() <-chan struct{} { return r.done }

func (r *Relay) Running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.current() != nil && r.failure == nil && !r.ended
}

func (r *Relay) Result() Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	var res Result
	if r.failure != nil {
		res.Failure = r.failure.Error()
	}
	for _, t := range r.turns {
		got := t.result
		if !t.final {
			got.Outcome, got.Detail = OutcomeLost, DetailAgentEnded
			if r.failure != nil {
				got.Outcome, got.Detail = OutcomeFailed, DetailRelayFailed
			}
		}
		res.Turns = append(res.Turns, got)
	}
	return res
}

func (r *Relay) current() *turn {
	for _, t := range slices.Backward(r.turns) {
		if !t.final {
			return t
		}
	}
	return nil
}

func (t *turn) finish(o Outcome, detail string) {
	t.final, t.result.Outcome, t.result.Detail = true, o, detail
}

func (r *Relay) fail(err error) error {
	r.mu.Lock()
	if r.failure == nil {
		r.failure = err
	}
	err = r.failure
	r.mu.Unlock()
	r.signalIdle()
	return err
}

func (r *Relay) signalIdle() {
	select {
	case r.idle <- struct{}{}:
	default:
	}
}

func (r *Relay) read() {
	defer func() {
		r.mu.Lock()
		r.ended = true
		r.mu.Unlock()
		close(r.done)
		r.signalIdle()
	}()
	for {
		line, err := r.lines.next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err == nil {
			err = r.handle(line)
		}
		if err != nil {
			_ = r.fail(err)
			r.lines.drain()
			return
		}
	}
}

func (r *Relay) handle(line []byte) error {
	in, err := decodeFrame(line)
	if err != nil {
		return err
	}
	if err := r.wire.recordIn(in.raw); err != nil {
		return err
	}
	switch in.kind {
	case frameResponse:
		id, ok := ownID(in.frame.ID)
		r.mu.Lock()
		handler := r.pending[id]
		delete(r.pending, id)
		r.mu.Unlock()
		if !ok || handler == nil {
			return protocolError("a response answers no request the relay sent")
		}
		handler(in)
		return nil
	case frameRequest:
		if in.frame.Method == "session/request_permission" {
			return r.answerPermission(in)
		}
		return r.wire.send(response{
			JSONRPC: jsonRPCVersion, ID: in.frame.ID,
			Error: &rpcError{Code: codeMethodNotFound, Message: "the client offers no such method"},
		}, "")
	case frameNotification:
		if in.frame.Method == "session/update" {
			return r.observe(in.frame.Params)
		}
	}
	return nil
}

func (r *Relay) answerPermission(in inbound) error {
	req, ok := decodePermissionRequest(in.frame.Params)
	r.mu.Lock()
	var answer Answer
	var fatal error
	switch {
	case !ok:
		answer = Answer{Reason: ReasonMalformed}
	case req.SessionID != r.session:
		answer, fatal = Answer{Reason: ReasonOtherSession}, protocolError("a permission request names another session")
	case r.asked[req.ToolCall.ToolCallID]:
		answer = answerFor(req, Decision{Reason: ReasonRepeatedCall})
	default:
		answer = answerFor(req, r.policy.Decide(req.ToolCall))
	}
	if ok {
		id := req.ToolCall.ToolCallID
		r.asked[id] = true
		if answer.Allowed {
			asked, approved := req.ToolCall, req.ToolCall
			r.allowed[id] = &approved
			if seen := r.calls[id]; seen != nil {
				asked.Locations = append(slices.Clone(seen.Locations), asked.Locations...)
			}
			r.calls[id] = &asked
			r.judged[id] = true
		} else {
			r.refused[id] = true
		}
	}
	if !answer.Allowed {
		if cur := r.current(); cur != nil {
			cur.refused = true
		}
	}
	r.mu.Unlock()
	outcome := map[string]string{"outcome": "cancelled"}
	if !answer.Cancelled() {
		outcome = map[string]string{"outcome": "selected", "optionId": answer.OptionID}
	}
	err := r.wire.send(response{JSONRPC: jsonRPCVersion, ID: in.frame.ID, Result: map[string]any{"outcome": outcome}}, string(answer.Reason))
	return errors.Join(fatal, err)
}

var unaskedKinds = map[string]bool{"search": true, "think": true}

func (r *Relay) observe(params json.RawMessage) error {
	var note struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string          `json:"sessionUpdate"`
			ToolCallID    string          `json:"toolCallId"`
			Kind          *string         `json:"kind"`
			Name          *string         `json:"name"`
			Title         *string         `json:"title"`
			Status        *string         `json:"status"`
			Locations     []Location      `json:"locations"`
			RawInput      json.RawMessage `json:"rawInput"`
			Args          json.RawMessage `json:"args"`
			Content       json.RawMessage `json:"content"`
		} `json:"update"`
	}
	if decodeLoose(params, &note) != nil || note.Update.SessionUpdate == "" {
		return protocolError("a session update is malformed")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if note.SessionID != r.session {
		return protocolError("a session update names another session")
	}
	u := note.Update
	if u.SessionUpdate != "tool_call" && u.SessionUpdate != "tool_call_update" {
		return nil
	}
	if !plainID(u.ToolCallID) {
		return protocolError("a tool call update has no id")
	}
	var content []ToolContent
	if len(u.Content) > 0 && decodeLoose(u.Content, &content) != nil {
		return protocolError("a tool call update's content is malformed")
	}
	call := r.calls[u.ToolCallID]
	if call == nil {
		call = &ToolCall{ToolCallID: u.ToolCallID}
		r.calls[u.ToolCallID] = call
	}
	if u.Kind != nil {
		call.Kind = *u.Kind
	}
	if u.Name != nil {
		call.Name = *u.Name
	}
	if u.Title != nil {
		call.Title = *u.Title
	}
	call.Locations = append(call.Locations, u.Locations...)
	if len(u.RawInput) > 0 {
		call.RawInput = u.RawInput
	}
	if len(u.Args) > 0 {
		call.Args = u.Args
	}
	if content != nil {
		call.Content = content
	}
	if !unaskedKinds[call.Kind] {
		r.judged[u.ToolCallID] = true
	}
	if u.Status == nil || *u.Status != "completed" {
		return nil
	}
	violation := ""
	switch {
	case r.refused[u.ToolCallID]:
		violation = DetailRefusedCallRan
	case !r.judged[u.ToolCallID]:
	case !r.policy.AcceptsCompleted(*call, r.allowed[u.ToolCallID]):
		violation = DetailUnapprovedCall
	}
	if violation == "" {
		return nil
	}
	cur := r.current()
	if cur == nil {
		return protocolError("a call ran outside any turn")
	}
	cur.violation = violation
	return nil
}

const (
	stopReasonEndTurn = "end_turn"
	otherStopReason   = "other"
)

var stopReasons = []string{stopReasonEndTurn, "max_tokens", "max_turn_requests", "refusal", "cancelled"}

func recordedStopReason(reason string) string {
	if slices.Contains(stopReasons, reason) {
		return reason
	}
	return otherStopReason
}

type promptAnswer struct {
	StopReason string `json:"stopReason"`
	Usage      *Usage `json:"usage"`
}

func decodePromptAnswer(f frame) (promptAnswer, bool) {
	var answer promptAnswer
	err := decodeLoose(f.Result, &answer)
	return answer, err == nil && (answer.Usage == nil || answer.Usage.valid())
}

func (r *Relay) finishTurn(t *turn, in inbound) {
	r.mu.Lock()
	defer func() {
		running := r.current() != nil
		r.mu.Unlock()
		if !running {
			r.signalIdle()
		}
	}()
	if t.final {
		return
	}
	if in.frame.Error != nil {
		detail := DetailPromptError
		if in.frame.Error.Code == codeUnauthenticated {
			detail = DetailSignedOut
		}
		t.finish(OutcomeFailed, detail)
		return
	}
	answer, ok := decodePromptAnswer(in.frame)
	if !ok {
		t.finish(OutcomeFailed, DetailPromptError)
		return
	}
	t.result.StopReason, t.result.Usage = recordedStopReason(answer.StopReason), answer.Usage
	switch {
	case t.violation != "":
		t.finish(OutcomeFailed, t.violation)
	case answer.StopReason == "cancelled" && t.cancelRequested:
		t.finish(OutcomeCancelled, "")
	case t.refused || answer.StopReason == "refusal":
		t.finish(OutcomeRefused, "")
	case answer.StopReason == "cancelled":
		t.finish(OutcomeFailed, DetailUnaskedCancel)
	case answer.StopReason == stopReasonEndTurn:
		t.finish(OutcomeCompleted, "")
	default:
		t.finish(OutcomeFailed, DetailStopReason)
	}
}
