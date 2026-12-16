package cordon

import (
	"bytes"
	"encoding/json"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

const usageAnswerTimeout = 15 * time.Second

const maxUsageAnswerBytes = 64 << 10

const usageOAuthScopes = "CLAUDE_CODE_OAUTH_SCOPES=user:inference user:profile"

var usageRequestFrame = func() []byte {
	type request struct {
		Subtype string `json:"subtype"`
	}
	body, err := json.Marshal(struct {
		Type      string  `json:"type"`
		RequestID string  `json:"request_id"`
		Request   request `json:"request"`
	}{"control_request", exec.ClaudeUsageRequestID, request{"get_usage"}})
	if err != nil {
		panic(err)
	}
	return append(body, '\n')
}()

type usageAnswer struct {
	mu       sync.Mutex
	armed    bool
	line     []byte
	overflow bool
	once     sync.Once
	answered chan struct{}
}

func newUsageAnswer() *usageAnswer {
	return &usageAnswer{answered: make(chan struct{})}
}

func (u *usageAnswer) arm() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.armed = true
}

func (u *usageAnswer) Write(p []byte) (int, error) {
	n := len(p)
	u.mu.Lock()
	defer u.mu.Unlock()
	for len(p) > 0 {
		chunk, rest, ended := bytes.Cut(p, []byte{'\n'})
		if u.armed && !u.overflow {
			if len(u.line)+len(chunk) > maxUsageAnswerBytes {
				u.line, u.overflow = u.line[:0], true
			} else {
				u.line = append(u.line, chunk...)
			}
		}
		if !ended {
			break
		}
		if u.armed && !u.overflow && answersUsageRequest(u.line) {
			u.once.Do(func() { close(u.answered) })
		}
		u.line, u.overflow, p = u.line[:0], false, rest
	}
	return n, nil
}

func answersUsageRequest(line []byte) bool {
	var frame struct {
		Type     string `json:"type"`
		Response struct {
			RequestID string `json:"request_id"`
		} `json:"response"`
	}
	return json.Unmarshal(line, &frame) == nil && frame.Type == "control_response" &&
		frame.Response.RequestID == exec.ClaudeUsageRequestID
}
