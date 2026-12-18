package acp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	MaxFrameBytes  = 960 << 10
	MaxRecordBytes = 1 << 20

	jsonRPCVersion = "2.0"

	codeMethodNotFound  = -32601
	codeUnauthenticated = -32000
	codeInvalidParams   = -32602
)

var ErrProtocol = errors.New("acp: the agent broke the protocol")

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type frame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type frameKind int

const (
	frameRequest frameKind = iota + 1
	frameNotification
	frameResponse
)

type inbound struct {
	kind  frameKind
	frame frame
	raw   []byte
}

func protocolError(reason string) error { return fmt.Errorf("%w: %s", ErrProtocol, reason) }

func decodeFrame(line []byte) (inbound, error) {
	if err := strictjson.RejectDuplicateJSONKeys(line); err != nil {
		return inbound{}, protocolError("a frame repeats a member name")
	}
	var f frame
	if err := strictjson.Decode(line, &f, strictjson.RejectInvalidUTF8, strictjson.Limit(MaxFrameBytes)); err != nil {
		return inbound{}, protocolError("a frame is not a JSON-RPC message")
	}
	if f.JSONRPC != jsonRPCVersion {
		return inbound{}, protocolError("a frame is not JSON-RPC 2.0")
	}
	hasID := len(f.ID) > 0
	if hasID && !validRequestID(f.ID) {
		return inbound{}, protocolError("a frame's id is neither an integer nor a string")
	}
	hasResult, hasError := len(f.Result) > 0, f.Error != nil
	switch {
	case f.Method != "" && !hasResult && !hasError && hasID:
		return inbound{kind: frameRequest, frame: f, raw: line}, nil
	case f.Method != "" && !hasResult && !hasError:
		return inbound{kind: frameNotification, frame: f, raw: line}, nil
	case f.Method == "" && hasID && hasResult != hasError && len(f.Params) == 0:
		return inbound{kind: frameResponse, frame: f, raw: line}, nil
	default:
		return inbound{}, protocolError("a frame is neither a request, a notification, nor a response")
	}
}

func validRequestID(id json.RawMessage) bool {
	switch id[0] {
	case '"':
		var s string
		return json.Unmarshal(id, &s) == nil && s != "" && len(s) <= 256
	default:
		_, err := strconv.ParseInt(string(id), 10, 64)
		return err == nil
	}
}

func ownID(id json.RawMessage) (int64, bool) {
	n, err := strconv.ParseInt(string(id), 10, 64)
	return n, err == nil && n > 0
}

type lineReader struct {
	r *bufio.Reader
}

func newLineReader(r io.Reader) *lineReader {
	return &lineReader{r: bufio.NewReaderSize(r, 64<<10)}
}

var errFrameTooLarge = protocolError(fmt.Sprintf("a frame exceeds %d bytes", MaxFrameBytes))

func (l *lineReader) next() ([]byte, error) {
	var line []byte
	for {
		part, err := l.r.ReadSlice('\n')
		if len(line)+len(part) > MaxFrameBytes+1 {
			return nil, errFrameTooLarge
		}
		line = append(line, part...)
		switch {
		case err == nil:
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(bytes.TrimSpace(line)) > 0:
			return nil, protocolError("the agent's output ends inside a frame")
		default:
			return nil, err
		}
	}
}

type record struct {
	Dir    string          `json:"dir"`
	Msg    json.RawMessage `json:"msg"`
	Policy string          `json:"policy,omitempty"`
}

type wire struct {
	sending    sync.Mutex
	mu         sync.Mutex
	agent      io.Writer
	transcript io.Writer
	err        error
}

var ErrTranscript = errors.New("acp: the transcript could not be written")

func (w *wire) recordIn(raw []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.record(record{Dir: "in", Msg: raw})
}

func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func (w *wire) send(msg any, policy string) error {
	body, err := encode(msg)
	if err != nil {
		return fmt.Errorf("acp: encode a frame: %w", err)
	}
	w.sending.Lock()
	defer w.sending.Unlock()
	w.mu.Lock()
	err = w.record(record{Dir: "out", Msg: body, Policy: policy})
	w.mu.Unlock()
	if err != nil {
		return err
	}
	if _, err := w.agent.Write(append(body, '\n')); err != nil {
		return fmt.Errorf("acp: write to the agent: %w", err)
	}
	return nil
}

func (w *wire) record(r record) error {
	if w.err != nil {
		return w.err
	}
	body, err := encode(r)
	if err == nil {
		_, err = w.transcript.Write(append(body, '\n'))
	}
	if err != nil {
		w.err = fmt.Errorf("%w: %w", ErrTranscript, err)
	}
	return w.err
}

type request struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (l *lineReader) drain() { _, _ = io.Copy(io.Discard, l.r) }
