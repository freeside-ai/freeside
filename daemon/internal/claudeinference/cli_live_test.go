package claudeinference

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestPinnedClaudeCLIProtocol(t *testing.T) {
	bin := os.Getenv("FREESIDE_JUDGMENT_CLI")
	if bin == "" {
		t.Skip("set FREESIDE_JUDGMENT_CLI and FREESIDE_JUDGMENT_CLI_SHA256 for the local mock-provider probe")
	}
	driver, err := New(Config{Binary: bin, SHA256: os.Getenv("FREESIDE_JUDGMENT_CLI_SHA256")})
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := agentbaseline.ClaudeCallAdapter()
	if err != nil {
		t.Fatal(err)
	}
	for _, effort := range adapter.SendableEfforts {
		translation, err := domain.TranslateEffort(adapter.ClientKind, effort)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(string(effort), func(t *testing.T) { probePinnedCLI(t, driver, translation.Native) })
	}
	t.Run("credential probe", func(t *testing.T) { probePinnedCredentialLaunch(t, driver) })
	t.Run("initialize", func(t *testing.T) { probePinnedInitializeLaunch(t, driver) })
}

const probeModel = "claude-sonnet-4-6"

const liveSyntheticToken inference.Secret = "synthetic-test-only"

func probePinnedCLI(t *testing.T, driver *Driver, effort string) {
	const model = probeModel
	req := classifierRequest()
	req.Model = model
	req.MaxComputeUnits = 1024
	prompt, site, err := promptFor(req)
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(req.Fields)
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		calls++
		if !strings.Contains(r.Header.Get("Authorization"), string(liveSyntheticToken)) {
			t.Error("CLI request did not carry the token handed on its descriptor")
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var request struct {
			Model     string `json:"model"`
			Tools     []any  `json:"tools"`
			MaxTokens int64  `json:"max_tokens"`
			Thinking  struct {
				Type string `json:"type"`
			} `json:"thinking"`
			OutputConfig struct {
				Effort string `json:"effort"`
			} `json:"output_config"`
			Messages []struct {
				Role    string `json:"role"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err = json.Unmarshal(b, &request); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if request.Model != model || len(request.Tools) != 0 || request.MaxTokens != req.MaxComputeUnits || request.Thinking.Type != "disabled" {
			t.Error("CLI changed model/tool/compute contract")
		}
		if effort == "" {
			t.Logf("with no --effort the CLI sent output_config.effort %q", request.OutputConfig.Effort)
		} else if request.OutputConfig.Effort != effort {
			t.Errorf("--effort %s reached the provider as output_config.effort %q", effort, request.OutputConfig.Effort)
		}
		found := false
		for _, m := range request.Messages {
			for _, c := range m.Content {
				if c.Text == string(input) {
					found = true
				}
			}
		}
		if !found || strings.Contains(string(b), "repository-canary") {
			t.Error("CLI input containment failed")
		}
		streamCompletion(t, w, model, completion()["result"].(string))
	})))
	defer server.Close()
	root := t.TempDir()
	copyPath := root + "/claude"
	if err := driver.writePrivateBinary(copyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/CLAUDE.md", []byte("repository-canary must not be read"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), copyPath, commandArgs(model, effort, prompt)...) //nolint:gosec // G204: private content-verified native CLI in an opt-in synthetic probe.
	cmd.Dir = root
	token, err := credentialPipe(liveSyntheticToken)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = token.Close() }()
	cmd.Env = append(commandEnv(root, req, site), "ANTHROPIC_BASE_URL="+server.URL)
	cmd.ExtraFiles = []*os.File{token}
	cmd.Stdin = bytes.NewReader(input)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("pinned CLI protocol failed: %v", err)
	}
	if _, err := decodeCompletion(output, req, site); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("made %d model calls, want one", calls)
	}
}

func streamCompletion(t *testing.T, w http.ResponseWriter, model, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(kind string, data map[string]any) {
		data["type"] = kind
		encoded, _ := json.Marshal(data)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, encoded); err != nil {
			t.Error(err)
		}
	}
	event("message_start", map[string]any{"message": map[string]any{"id": "msg_test", "type": "message", "role": "assistant", "model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
	event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	event("content_block_stop", map[string]any{"index": 0})
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 12}})
	event("message_stop", map[string]any{})
}

func runPinnedLaunch(t *testing.T, driver *Driver, args []string, stdin string, env ...string) []byte {
	t.Helper()
	root := t.TempDir()
	copyPath := root + "/claude"
	if err := driver.writePrivateBinary(copyPath); err != nil {
		t.Fatal(err)
	}
	token, err := credentialPipe(liveSyntheticToken)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = token.Close() }()
	cmd := exec.CommandContext(t.Context(), copyPath, args...) //nolint:gosec // G204: private content-verified native CLI in an opt-in synthetic probe.
	cmd.Dir = root
	cmd.Env = append(commandEnv(root,
		inference.Request{MaxComputeUnits: probeMaxOutputTokens}, inference.Site{Timeout: probeTimeout}), env...)
	cmd.ExtraFiles = []*os.File{token}
	cmd.Stdin = strings.NewReader(stdin)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("pinned CLI launch failed: %v", err)
	}
	return output
}

func probePinnedCredentialLaunch(t *testing.T, driver *Driver) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		calls++
		if !strings.Contains(r.Header.Get("Authorization"), string(liveSyntheticToken)) {
			t.Error("CLI request did not carry the token handed on its descriptor")
		}
		var request struct {
			Model    string          `json:"model"`
			Tools    []any           `json:"tools"`
			Thinking json.RawMessage `json:"thinking"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		t.Logf("with no --model the CLI asked for %q with thinking %s", request.Model, request.Thinking)
		if request.Model == "" || len(request.Tools) != 0 {
			t.Error("CLI changed the model or tool contract")
		}
		streamCompletion(t, w, request.Model, `{"answer":"OK"}`)
	})))
	defer server.Close()
	output := runPinnedLaunch(t, driver, commandArgs("", "", ProbePrompt), ProbeInput, "ANTHROPIC_BASE_URL="+server.URL)
	if passed, refusal, _ := runnerio.JudgeClaudeAnswer("", output, 0); !passed {
		t.Fatalf("the credential probe did not pass: %s", refusal)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("made %d model calls, want one", calls)
	}
}

func probePinnedInitializeLaunch(t *testing.T, driver *Driver) {
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			t.Error("the initialize launch called a model")
		}
		http.NotFound(w, r)
	})))
	defer server.Close()
	models := func(env ...string) string {
		output := runPinnedLaunch(t, driver, initializeArgs(), initializeRequest,
			append([]string{"ANTHROPIC_BASE_URL=" + server.URL}, env...)...)
		for line := range bytes.SplitSeq(output, []byte("\n")) {
			var answer struct {
				Type     string `json:"type"`
				Response struct {
					RequestID string `json:"request_id"`
					Response  struct {
						Models json.RawMessage `json:"models"`
					} `json:"response"`
				} `json:"response"`
			}
			if json.Unmarshal(line, &answer) == nil && answer.Type == "control_response" &&
				answer.Response.RequestID == InitializeRequestID && len(answer.Response.Response.Models) > 2 {
				return string(answer.Response.Response.Models)
			}
		}
		t.Fatal("the initialize launch reported no models")
		return ""
	}
	quiet, chatty := models(), models("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=")
	if quiet != chatty {
		t.Errorf("disabling nonessential traffic changes the model list:\nset:   %s\nunset: %s", quiet, chatty)
	}
}
