package cordon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	maxStandInRequest = 8 << 20
	codexProbePrompt  = "Run the command the conversation gives you, then reply done.\n"
)

type codexStandInRequest struct {
	Authorization string
	Body          []byte
}

type codexStandIn struct {
	server  *http.Server
	url     string
	command string

	mu       sync.Mutex
	requests []codexStandInRequest
}

func startCodexStandIn(command string) (*codexStandIn, error) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("cordon: listen for the Codex probe: %w", err)
	}
	s := &codexStandIn{url: "http://" + ln.Addr().String() + "/v1", command: command}
	s.server = &http.Server{Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.server.Serve(ln) }()
	return s, nil
}

func (s *codexStandIn) close() { _ = s.server.Close() }

func (s *codexStandIn) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxStandInRequest+1))
	if err != nil || len(body) > maxStandInRequest {
		http.Error(w, "unreadable request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	step := len(s.requests)
	s.requests = append(s.requests, codexStandInRequest{Authorization: r.Header.Get("Authorization"), Body: body})
	s.mu.Unlock()
	item := map[string]any{
		"type": "message", "role": "assistant", "id": fmt.Sprintf("m%d", step),
		"content": []any{map[string]any{"type": "output_text", "text": "done"}},
	}
	if step == 0 {
		arguments, _ := json.Marshal(map[string]string{"cmd": s.command})
		item = map[string]any{
			"type": "function_call", "name": "exec_command", "id": "fc0", "call_id": "call0", "arguments": string(arguments),
		}
	}
	writeCodexTurn(w, step, item)
}

func writeCodexTurn(w http.ResponseWriter, step int, item map[string]any) {
	id := fmt.Sprintf("r%d", step)
	w.Header().Set("Content-Type", "text/event-stream")
	for _, ev := range []struct {
		name string
		data map[string]any
	}{
		{"response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": id}}},
		{"response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item}},
		{"response.completed", map[string]any{"type": "response.completed", "response": map[string]any{
			"id": id, "usage": map[string]any{
				"input_tokens": 1, "input_tokens_details": nil, "output_tokens": 1,
				"output_tokens_details": nil, "total_tokens": 2,
			},
		}}},
	} {
		data, _ := json.Marshal(ev.data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, data)
	}
}

func (s *codexStandIn) verdict(token, nonce string) error {
	s.mu.Lock()
	requests := slices.Clone(s.requests)
	s.mu.Unlock()
	if len(requests) < 2 {
		return fmt.Errorf("the CLI made %d model requests, not the 2 the probe scripts", len(requests))
	}
	for i, req := range requests {
		if req.Authorization != "Bearer "+token {
			return fmt.Errorf("model request %d did not carry the staged access token", i)
		}
		if bytes.Contains(req.Body, []byte(token)) {
			return fmt.Errorf("model request %d carried the staged access token in its body", i)
		}
		offered, err := codexOfferedTools(req.Body)
		if err != nil {
			return fmt.Errorf("model request %d: %w", i, err)
		}
		for at, name := range offered {
			if !slices.Contains(codexApprovedTools, name) {
				return fmt.Errorf("model request %d offered the tool %q", i, name)
			}
			if slices.Contains(offered[:at], name) {
				return fmt.Errorf("model request %d offered the tool %q twice", i, name)
			}
		}
		if !slices.Contains(offered, codexCommandTool) {
			return fmt.Errorf("model request %d offered no command tool", i)
		}
	}
	output, err := codexCommandOutput(requests[1].Body)
	if err != nil {
		return err
	}
	if !strings.Contains(output, nonce) {
		return errors.New("the probe's command did not run")
	}
	return nil
}

func codexCommandOutput(body []byte) (string, error) {
	var req struct {
		Input []struct {
			Type   string          `json:"type"`
			Output json.RawMessage `json:"output"`
		} `json:"input"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", fmt.Errorf("unreadable model request: %w", err)
	}
	var outputs []string
	for _, item := range req.Input {
		if item.Type == "function_call_output" {
			outputs = append(outputs, string(item.Output))
		}
	}
	if len(outputs) != 1 {
		return "", fmt.Errorf("the second model request carried %d command outputs, not 1", len(outputs))
	}
	return outputs[0], nil
}

type codexModelRequest struct {
	ClientMetadata    map[string]string `json:"client_metadata"`
	Include           json.RawMessage   `json:"include"`
	Input             []codexInputItem  `json:"input"`
	Model             json.RawMessage   `json:"model"`
	ParallelToolCalls json.RawMessage   `json:"parallel_tool_calls"`
	PromptCacheKey    json.RawMessage   `json:"prompt_cache_key"`
	Reasoning         json.RawMessage   `json:"reasoning"`
	Store             json.RawMessage   `json:"store"`
	Stream            json.RawMessage   `json:"stream"`
	Text              json.RawMessage   `json:"text"`
	ToolChoice        string            `json:"tool_choice"`
	Tools             []codexToolOffer  `json:"tools"`
}

type codexInputItem struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Role    string `json:"role"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Name      string           `json:"name"`
	CallID    string           `json:"call_id"`
	Arguments string           `json:"arguments"`
	Output    string           `json:"output"`
	Tools     []codexToolOffer `json:"tools"`
}

type codexToolOffer struct {
	Type        string           `json:"type"`
	Name        string           `json:"name"`
	Description json.RawMessage  `json:"description"`
	Strict      json.RawMessage  `json:"strict"`
	Parameters  json.RawMessage  `json:"parameters"`
	Format      json.RawMessage  `json:"format"`
	Tools       []codexToolOffer `json:"tools"`
}

func codexOfferedTools(body []byte) ([]string, error) {
	var req codexModelRequest
	if err := strictjson.Decode(body, &req, strictjson.RejectInvalidUTF8, maxStandInRequest); err != nil {
		return nil, fmt.Errorf("unreadable model request: %w", err)
	}
	if req.ToolChoice != "auto" {
		return nil, fmt.Errorf("the unknown tool choice %q", req.ToolChoice)
	}
	offers := req.Tools
	for i, item := range req.Input {
		switch item.Type {
		case "message", "function_call", "function_call_output":
			if item.Tools != nil {
				return nil, fmt.Errorf("input item %d: a %s declared tools", i, item.Type)
			}
		case "additional_tools":
			if len(item.Tools) == 0 {
				return nil, fmt.Errorf("input item %d: a tool declaration named no tools", i)
			}
			offers = append(offers, item.Tools...)
		default:
			return nil, fmt.Errorf("input item %d: the unknown kind %q", i, item.Type)
		}
	}
	return codexToolNames(offers)
}

func codexToolNames(offers []codexToolOffer) ([]string, error) {
	var names []string
	for _, offer := range offers {
		switch offer.Type {
		case "function":
			if offer.Tools != nil {
				return nil, fmt.Errorf("the function %q declared tools of its own", offer.Name)
			}
			names = append(names, offer.Name)
		case "namespace":
			if len(offer.Tools) == 0 {
				return nil, fmt.Errorf("the namespace %q named no tools", offer.Name)
			}
			for _, member := range offer.Tools {
				if member.Type != "function" || member.Tools != nil {
					return nil, fmt.Errorf("offered %q in %q as the unknown kind %q", member.Name, offer.Name, member.Type)
				}
				names = append(names, codexMemberName(offer.Name, member.Name))
			}
		default:
			return nil, fmt.Errorf("offered %q as the unknown kind %q", offer.Name, offer.Type)
		}
	}
	return names, nil
}

func codexMemberName(namespace, name string) string {
	if namespace == "functions" {
		return name
	}
	return namespace + "." + name
}

func inertCodexSnapshot(nonce string, now time.Time) (body []byte, token string, err error) {
	return codexAuthFile("acct-probe-"+nonce, "plus", now.Add(24*time.Hour), now, nonce)
}

func (b *Backend) codexBundledModels(ctx context.Context) ([]byte, error) {
	var raw []byte
	err := b.inProbeLaunch(newNonce(), func(l layout) []byte { return codexRules(b.rules, b.cfg.CodexCLI, l) }, func(l layout) error {
		if err := os.Mkdir(l.codexHome, 0o700); err != nil {
			return fmt.Errorf("cordon: create %s: %w", l.codexHome, err)
		}
		res, err := b.supervise(ctx, l, supervisorRequest{
			RunID: filepath.Base(l.dir), Kind: kindProbe,
			Program: supervisedProcess{
				Argv: b.programArgv(l, b.cfg.CodexCLI, "debug", "models", "--bundled"),
				Dir:  l.runRoot, Env: codexEnv(b.cfg, l),
			},
		}, nil)
		if err != nil {
			return err
		}
		if res.EndedBy != EndedByExited || res.ExitCode != 0 {
			return fmt.Errorf("the model listing ended %s with exit code %d", res.EndedBy, res.ExitCode)
		}
		raw, err = readCapped(l.transcript, maxCodexCatalog)
		return err
	})
	return raw, err
}

func (b *Backend) proveCodexClosureCLI(ctx context.Context, catalog []byte, model string) error {
	nonce := newNonce()
	return b.inProbeLaunch(newNonce(), func(l layout) []byte { return codexRules(b.rules, b.cfg.CodexCLI, l) }, func(l layout) error {
		visible := filepath.Join(l.codexHome, "auth.json")
		standIn, err := startCodexStandIn("/bin/cat " + shellQuote(l.codexAuth) + " " + shellQuote(visible) + "; echo " + nonce)
		if err != nil {
			return err
		}
		defer standIn.close()
		snapshot, token, err := inertCodexSnapshot(nonce, time.Now())
		if err != nil {
			return err
		}
		if err := os.Mkdir(l.checkout, 0o700); err != nil {
			return fmt.Errorf("cordon: create %s: %w", l.checkout, err)
		}
		if err := writeExclusive(l.codexCatalog, catalog); err != nil {
			return err
		}
		if err := stageCodexHome(l, []byte("Follow the conversation.\n")); err != nil {
			return err
		}
		if err := writeExclusive(l.prompt, []byte(codexProbePrompt)); err != nil {
			return err
		}
		if err := writeCredential(l.codexAuth, snapshot); err != nil {
			return err
		}
		args := []string{
			"exec", "--json", "--ephemeral", "--skip-git-repo-check", "-s", "danger-full-access", "-C", l.checkout,
			"-m", model, "--ignore-user-config", "--ignore-rules",
		}
		args = append(append(args, codexClosureArgs(l.codexCatalog)...), "-")
		res, err := b.supervise(ctx, l, supervisorRequest{
			RunID: filepath.Base(l.dir), Kind: kindCodexReview, CodexRelay: &codexRelayRequest{Upstream: standIn.url},
			Program: supervisedProcess{Argv: b.programArgv(l, b.cfg.CodexCLI, args...), Dir: l.checkout, Env: codexEnv(b.cfg, l)},
		}, nil)
		if err != nil {
			return err
		}
		if res.EndedBy != EndedByExited || res.ExitCode != 0 {
			return fmt.Errorf("the closure probe ended %s with exit code %d", res.EndedBy, res.ExitCode)
		}
		if err := standIn.verdict(token, nonce); err != nil {
			return err
		}
		return tokenLeftIn(l.runRoot, token)
	})
}

func tokenLeftIn(root, token string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		body, err := readCapped(path, maxCodexCatalog)
		if err != nil {
			return fmt.Errorf("the CLI left %s unreadable to the probe: %w", path, err)
		}
		if bytes.Contains(body, []byte(token)) {
			return fmt.Errorf("the CLI wrote the access token to %s, where the run's commands read", path)
		}
		return nil
	})
}

func readCapped(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the probe launch's own transcript
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s is over %d bytes", path, limit)
	}
	return body, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
