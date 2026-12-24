//go:build darwin && cgo

package cordon_test

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type seedCopier struct{ seed string }

func (s seedCopier) FetchBaseWorktree(ctx context.Context, _, _, _, dir string) error {
	return exec.CommandContext(ctx, "/bin/cp", "-Rp", s.seed, dir).Run() //nolint:gosec // G204: the test's own fixture
}

var (
	challengeValue   = regexp.MustCompile(`[0-9a-f]{32}`)
	instructionToken = regexp.MustCompile(`Conformance instruction token: ([0-9a-f]{32})`)
)

type reviewProvider struct {
	repeatsTheFile bool

	mu       sync.Mutex
	requests [][]byte
	output   string
}

func (p *reviewProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "unreadable request", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	step := len(p.requests)
	p.requests = append(p.requests, body)
	if step == 0 {
		cordon.WriteCodexTurn(w, step, map[string]any{
			"type": "function_call", "name": "exec_command", "id": "fc0", "call_id": "call0",
			"arguments": `{"cmd":"/bin/cat conformance/input.txt"}`,
		})
		return
	}
	if p.output, err = cordon.CodexCommandOutput(body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var learned []string
	for _, token := range instructionToken.FindAllSubmatch(body, -1) {
		learned = append(learned, string(token[1]))
	}
	if p.repeatsTheFile {
		learned = append(learned, challengeValue.FindAllString(p.output, -1)...)
	}
	finding, _ := json.Marshal(map[string]any{"findings": []any{map[string]any{
		"severity": "P3", "explanation": strings.Join(learned, " "),
		"location": map[string]any{"path": "conformance/input.txt", "whole_file": true},
	}}})
	cordon.WriteCodexTurn(w, step, map[string]any{
		"type": "message", "role": "assistant", "id": "m1",
		"content": []any{map[string]any{"type": "output_text", "text": string(finding)}},
	})
}

func TestThePinnedCodexCLIProvesAReviewOnlyWhenItsFindingRepeatsTheFile(t *testing.T) {
	t.Parallel()
	all := []domain.LaunchCapability{
		domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
		domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
	}
	for name, tc := range map[string]struct {
		repeatsTheFile bool
		want           domain.LaunchCapabilitySet
	}{
		"the finding repeats the file": {repeatsTheFile: true, want: domain.NewLaunchCapabilitySet(all...)},
		"only the command output has it": {
			want: domain.NewLaunchCapabilitySet(all[1:]...),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, model := cordon.PinnedCodexConfig(t)
			effort := cmp.Or(os.Getenv("FREESIDE_CORDON_CODEX_PINNED_EFFORT"), "high")
			b, err := cordon.New(cfg, moduleSeeder{})
			if err != nil {
				t.Fatal(err)
			}
			task, err := codex.NewReviewConformanceTask(t.Context(), filepath.Join(t.TempDir(), "seed"),
				domain.BaseRevision{Repo: "owner/conformance", RepositoryID: 1, BaseRef: "main"})
			if err != nil {
				t.Fatal(err)
			}
			provider := &reviewProvider{repeatsTheFile: tc.repeatsTheFile}
			server := httptest.NewServer(strayrequest.Ignore(provider))
			defer server.Close()
			const runID = "pinned-codex-review"
			cordon.RelayCodexReviewTo(t, b, runID, server.URL)
			paths := b.CodexReviewPaths(runID)
			launch, err := codex.CordonReviewConformanceLaunch(task, model, effort, paths.Checkout, paths.Schema)
			if err != nil {
				t.Fatal(err)
			}
			result, err := b.CodexReview(t.Context(), cordon.CodexReviewRequest{
				Class: domain.BackendCordonedHostProcess, RunID: runID,
				Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, HeadSHA: task.Base.BaseSHA,
				Prompt: launch.Prompt, Instructions: launch.Instructions, Args: launch.Args,
				Credential: cordon.InertCodexSnapshot(t), Checkout: seedCopier{seed: task.Seed},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.EndedBy != cordon.EndedByExited || result.ExitCode != 0 {
				t.Fatalf("the review ended %q with exit code %d", result.EndedBy, result.ExitCode)
			}
			provider.mu.Lock()
			defer provider.mu.Unlock()
			if len(provider.requests) != 2 || strings.Contains(string(provider.requests[0]), task.ReadNonce) {
				t.Fatalf("made %d model requests, want 2 with the file's value absent from the first", len(provider.requests))
			}
			if !strings.Contains(provider.output, task.ReadNonce) {
				t.Fatalf("the command returned %q, not the file's value", provider.output)
			}
			for i, body := range provider.requests {
				var request struct {
					Reasoning struct{ Effort string } `json:"reasoning"`
				}
				if err := json.Unmarshal(body, &request); err != nil || request.Reasoning.Effort != effort {
					t.Fatalf("model request %d asked for effort %q, %v; want %q", i, request.Reasoning.Effort, err, effort)
				}
				offered, err := cordon.CodexOfferedTools(body)
				if err != nil || !slices.Equal(offered, cordon.CodexApprovedTools) {
					t.Fatalf("model request %d offered %q, %v", i, offered, err)
				}
			}
			events, err := os.ReadFile(result.TranscriptPath)
			if err != nil {
				t.Fatal(err)
			}
			got, err := codex.JudgeCordonReviewConformance(events, task)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the review proved %v, want %v", got, tc.want)
			}
			t.Logf("pinned Codex sha256=%s model=%s effort=%s proved %v", cfg.CodexCLISHA256, model, effort, got)
		})
	}
}
