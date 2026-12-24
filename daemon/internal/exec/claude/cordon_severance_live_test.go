//go:build darwin

package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const loopbackOnlyProfile = `(version 1)(allow default)(deny network-outbound)(allow network-outbound (remote ip "localhost:*"))`

func TestLiveCordonedClaudeSeverance(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_CORDON_SEVERANCE_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_SEVERANCE_LIVE_TEST=1 and FREESIDE_CORDON_LIVE_CLI to ask the host CLI which plugins a cordoned launch loads")
	}
	cli := os.Getenv("FREESIDE_CORDON_LIVE_CLI")
	if cli == "" {
		t.Fatal("FREESIDE_CORDON_LIVE_CLI is unset; the cordoned severance check needs it")
	}
	version := loopbackOnly(t.Context(), cli, "--version")
	version.Env = []string{"HOME=" + t.TempDir()}
	reported, err := version.Output()
	if err != nil {
		t.Fatalf("%s --version: %v", cli, err)
	}
	t.Logf("agent CLI %s", bytes.TrimSpace(reported))

	const model, effort = "claude-opus-5-5", "high"
	for _, launch := range []domain.StageName{
		domain.StageNameSpecification, domain.StageNameImplementation, domain.StageNameReview,
	} {
		t.Run(string(launch), func(t *testing.T) {
			t.Parallel()
			task, err := NewConformanceTask(t.Context(), t.TempDir(), domain.BaseRevision{
				Repo: "freeside-ai/conformance", RepositoryID: 1, BaseRef: "refs/heads/main",
			})
			if err != nil {
				t.Fatal(err)
			}
			var transcript []byte
			var severed bool
			if launch == domain.StageNameReview {
				review, err := CordonReviewConformanceLaunch(task, model, effort)
				if err != nil {
					t.Fatal(err)
				}
				transcript = runLoopbackClaude(t, cli, task.Seed, review.Instructions, review.Args)
				observed, err := JudgeCordonReviewConformance(withSuccessfulResult(transcript), task)
				if err != nil {
					t.Fatal(err)
				}
				severed = observed.Has(domain.LaunchCapContextSeverance)
			} else {
				id := domain.InvocationID("cordon-severance-" + string(launch))
				writer, _, err := CordonConformanceLaunch(t.Context(), CordonConformanceInput{
					Task: task, Launch: launch, InvocationID: id, Identity: "cordon-severance",
					RouteModelID: model, NativeEffort: effort,
				})
				if err != nil {
					t.Fatal(err)
				}
				transcript = runLoopbackClaude(t, cli, task.Seed, writer.Instructions.Body, writer.Args)
				severed, _, err = judgeConformanceTranscript(transcript, sessionIDFor(id))
				if err != nil {
					t.Fatal(err)
				}
			}
			if !severed {
				t.Fatalf("the init event does not prove context severance: %s", initEvent(transcript))
			}
			t.Logf("severed: %s", initEvent(transcript))
		})
	}
}

func withSuccessfulResult(transcript []byte) []byte {
	return append(bytes.Clone(transcript), "\n"+`{"type":"result","subtype":"success","is_error":false}`+"\n"...)
}

func loopbackOnly(ctx context.Context, cli string, args ...string) *osexec.Cmd {
	argv := append([]string{"-p", loopbackOnlyProfile, "--", cli}, args...)
	return osexec.CommandContext(ctx, "/usr/bin/sandbox-exec", argv...) //nolint:gosec // G204: the CLI the test was given
}

func runLoopbackClaude(t *testing.T, cli, worktree string, instructions []byte, args []string) []byte {
	t.Helper()
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"stand-in"}}`)
	})))
	defer server.Close()

	root := t.TempDir()
	home, config, tmp := filepath.Join(root, "home"), filepath.Join(root, "config"), filepath.Join(root, "tmp")
	for _, dir := range []string{home, config, tmp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	instructionsPath := filepath.Join(root, "CLAUDE.md")
	if err := os.WriteFile(instructionsPath, instructions, 0o600); err != nil {
		t.Fatal(err)
	}

	tokenReader, tokenWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tokenReader.Close() }()
	_, writeErr := io.WriteString(tokenWriter, runnerio.SetupTokenPrefix+"01-"+strings.Repeat("a", 93))
	if err := errors.Join(writeErr, tokenWriter.Close()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := loopbackOnly(ctx, cli, cordon.AgentArgs(instructionsPath, args)...)
	cmd.Dir = worktree
	cmd.Env = []string{
		"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "TMPDIR=" + tmp, "CLAUDE_CONFIG_DIR=" + config,
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=3", "ANTHROPIC_BASE_URL=" + server.URL,
	}
	cmd.Stdin = strings.NewReader(`{"type":"user","message":{"role":"user","content":"Reply with one word."}}` + "\n")
	cmd.ExtraFiles = []*os.File{tokenReader}
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *osexec.ExitError
	if ctx.Err() != nil || err != nil && !errors.As(err, &exit) {
		t.Fatalf("run the agent CLI: %v (%v); %s; stderr: %s", err, ctx.Err(), initEvent(stdout.Bytes()), stderr.Bytes())
	}
	if stdout.Len() == 0 {
		t.Fatalf("the agent CLI wrote no transcript: %v; stderr: %s", err, stderr.Bytes())
	}
	return stdout.Bytes()
}

func initEvent(transcript []byte) string {
	scanner := bufio.NewScanner(bytes.NewReader(transcript))
	scanner.Buffer(make([]byte, 4096), 16<<20)
	for scanner.Scan() {
		var record struct {
			Type       string          `json:"type"`
			Subtype    string          `json:"subtype"`
			MCPServers json.RawMessage `json:"mcp_servers"`
			Plugins    json.RawMessage `json:"plugins"`
		}
		if json.Unmarshal(scanner.Bytes(), &record) == nil && record.Type == "system" && record.Subtype == "init" {
			return "plugins " + string(record.Plugins) + ", mcp_servers " + string(record.MCPServers)
		}
	}
	return "no init event"
}
