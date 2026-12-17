package clicontract

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxRequestBytes = 16 << 20

type crashPoint int

const (
	crashBeforeAnswer crashPoint = iota + 1
	crashDuringAnswer
)

type hold struct {
	point   crashPoint
	reached chan struct{}
	once    sync.Once
}

type meeting struct {
	awaited map[string]bool
	all     chan struct{}
}

type provider struct {
	listener net.Listener
	server   *http.Server

	mu       sync.Mutex
	requests []string
	holds    map[string]*hold
	meeting  *meeting
}

func startProvider() (*provider, error) {
	listener, err := (&net.ListenConfig{}).Listen(noDeadline, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start the stand-in provider: %w", err)
	}
	p := &provider{listener: listener, holds: map[string]*hold{}}
	p.server = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = p.server.Serve(listener) }()
	return p, nil
}

func (p *provider) port() int { return p.listener.Addr().(*net.TCPAddr).Port }

func (p *provider) url() string { return fmt.Sprintf("http://127.0.0.1:%d", p.port()) }

func (p *provider) close() error { return p.server.Close() }

func (p *provider) holdAt(marker string, point crashPoint) *hold {
	h := &hold{point: point, reached: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holds[marker] = h
	return h
}

func (p *provider) release(marker string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.holds, marker)
}

func (p *provider) meet(markers ...string) {
	m := &meeting{awaited: map[string]bool{}, all: make(chan struct{})}
	for _, marker := range markers {
		m.awaited[marker] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.meeting = m
}

func (p *provider) arrive(marker string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.arriveLocked(marker)
}

func (p *provider) arriveLocked(marker string) {
	if !p.meeting.awaited[marker] {
		return
	}
	delete(p.meeting.awaited, marker)
	if len(p.meeting.awaited) == 0 {
		close(p.meeting.all)
	}
}

func (p *provider) sentWith(marker string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var sent []string
	for _, request := range p.requests {
		if strings.Contains(request, marker) {
			sent = append(sent, request)
		}
	}
	return sent
}

func (p *provider) record(body string) (held *hold, together <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, body)
	for marker, h := range p.holds {
		if strings.Contains(body, marker) {
			return h, nil
		}
	}
	if p.meeting == nil {
		return nil, nil
	}
	for marker := range p.meeting.awaited {
		if strings.Contains(body, marker) {
			p.arriveLocked(marker)
		}
	}
	return nil, p.meeting.all
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		http.Error(w, "unreadable request", http.StatusBadRequest)
		return
	}
	var events []event
	switch {
	case r.Method != http.MethodPost:
		http.NotFound(w, r)
		return
	case r.URL.Path == "/v1/messages":
		events = claudeAnswer
	case r.URL.Path == "/v1/responses":
		events = codexAnswer
	default:
		p.record(string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
		return
	}
	held, together := p.record(string(body))
	if together != nil {
		select {
		case <-together:
		case <-r.Context().Done():
			return
		}
	}
	if held != nil && held.point == crashBeforeAnswer {
		held.wait(r)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for i, e := range events {
		body, err := json.Marshal(e.data)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.name, body)
		if held != nil && i == len(events)/2 {
			_ = http.NewResponseController(w).Flush()
			held.wait(r)
			return
		}
	}
}

func (h *hold) wait(r *http.Request) {
	h.once.Do(func() { close(h.reached) })
	<-r.Context().Done()
}

type fields map[string]any

type event struct {
	name string
	data fields
}

const answer = "stand-in answer"

var claudeAnswer = []event{
	{"message_start", fields{"type": "message_start", "message": fields{
		"id": "msg_standin", "type": "message", "role": "assistant", "model": "stand-in", "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": fields{"input_tokens": 1, "output_tokens": 1},
	}}},
	{"content_block_start", fields{
		"type": "content_block_start", "index": 0, "content_block": fields{"type": "text", "text": ""},
	}},
	{"content_block_delta", fields{
		"type": "content_block_delta", "index": 0, "delta": fields{"type": "text_delta", "text": answer},
	}},
	{"content_block_stop", fields{"type": "content_block_stop", "index": 0}},
	{"message_delta", fields{
		"type": "message_delta", "delta": fields{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": fields{"output_tokens": 1},
	}},
	{"message_stop", fields{"type": "message_stop"}},
}

var codexAnswer = []event{
	{"response.created", fields{"type": "response.created", "response": fields{"id": "resp_standin"}}},
	{"response.output_item.done", fields{
		"type": "response.output_item.done", "output_index": 0, "item": fields{
			"type": "message", "role": "assistant", "id": "msg_standin",
			"content": []any{fields{"type": "output_text", "text": answer}},
		},
	}},
	{"response.completed", fields{"type": "response.completed", "response": fields{
		"id": "resp_standin", "usage": fields{
			"input_tokens": 1, "input_tokens_details": nil, "output_tokens": 1,
			"output_tokens_details": nil, "total_tokens": 2,
		},
	}}},
}
