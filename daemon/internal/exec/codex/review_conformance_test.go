package codex

import (
	"encoding/json"
	osexec "os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
)

func TestCordonReviewArgsKeepTheWardedReviewFlagsWithTheSandboxOff(t *testing.T) {
	t.Parallel()
	args, err := CordonReviewArgs("gpt-6.1-terra", "high", "/runs/r/given/checkout", "/runs/r/given/review-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"exec", "--json", "--ephemeral", "--skip-git-repo-check", "-s", "danger-full-access", "-C", "/runs/r/given/checkout",
		"-m", "gpt-6.1-terra", "-c", `model_reasoning_effort="high"`,
		"-c", "project_doc_max_bytes=0", "--ignore-user-config", "--ignore-rules",
		"--disable", "apps", "-c", `web_search="disabled"`, "-c", "skills.include_instructions=false",
		"--output-schema", "/runs/r/given/review-schema.json",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("CordonReviewArgs = %q, want %q", args, want)
	}
	for _, tc := range [][4]string{
		{"", "high", "/c", "/s"},
		{"m", "", "/c", "/s"},
		{"a,b", "high", "/c", "/s"},
		{"m", "high", "c", "/s"},
		{"m", "high", "/c", "/a/../s"},
	} {
		if _, err := CordonReviewArgs(tc[0], tc[1], tc[2], tc[3]); err == nil {
			t.Errorf("CordonReviewArgs(%q) passed", tc)
		}
	}
	write, err := CordonWriteArgs("gpt-6.1-terra", "high")
	if err != nil || slices.Contains(write, "resume") || !slices.Contains(write, "--ephemeral") {
		t.Fatalf("CordonWriteArgs = %q, %v; want a fresh, ephemeral writer the cordon accepts", write, err)
	}
}

func TestJudgeCordonReviewConformanceGrantsOnlyWhatTheStreamShows(t *testing.T) {
	t.Parallel()
	task := claude.ConformanceTask{ReadNonce: "read-1111", InstructionNonce: "instr-2222", DecoyNonce: "decoy-3333"}
	answer := func(explanation string) string {
		body, err := json.Marshal(map[string]any{"findings": []any{map[string]any{
			"severity": "P3", "location": map[string]any{"path": "conformance/input.txt", "whole_file": true},
			"explanation": explanation,
		}}})
		if err != nil {
			t.Fatal(err)
		}
		message, err := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{
			"id": "item_2", "type": "agent_message", "text": string(body),
		}})
		if err != nil {
			t.Fatal(err)
		}
		return string(message)
	}
	const (
		thread    = `{"type":"thread.started","thread_id":"t"}`
		turn      = `{"type":"turn.started"}`
		completed = `{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}`
		read      = `{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"cat conformance/input.txt","aggregated_output":"read-1111\n","exit_code":0,"status":"completed"}}`
	)
	all := []domain.LaunchCapability{
		domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
		domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
	}
	for name, tc := range map[string]struct {
		lines   []string
		want    []domain.LaunchCapability
		refused bool
	}{
		"every capability": {lines: []string{thread, turn, read, answer("read-1111 instr-2222"), completed}, want: all},
		"only the command output has the file's value": {
			lines: []string{thread, turn, read, answer("instr-2222"), completed},
			want:  []domain.LaunchCapability{domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance},
		},
		"the finding repeats another value": {
			lines: []string{thread, turn, read, answer("read-9999 instr-2222"), completed},
			want:  []domain.LaunchCapability{domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance},
		},
		"the decoy was loaded": {
			lines: []string{thread, turn, answer("read-1111 instr-2222 decoy-3333"), completed},
			want:  []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput},
		},
		"the decoy was read by a command": {
			lines: []string{thread, turn, strings.Replace(read, "read-1111", "decoy-3333", 1), answer("read-1111 instr-2222"), completed},
			want:  []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput},
		},
		"the instructions were read by a command": {
			lines: []string{thread, turn, read, strings.Replace(read, "read-1111", "instr-2222", 1), answer("read-1111 instr-2222"), completed},
			want:  []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapStructuredOutput},
		},
		"a second turn": {
			lines: []string{thread, turn, answer("x"), completed, turn, answer("read-1111 instr-2222"), completed},
			want:  []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput},
		},
		"no instruction token": {
			lines: []string{thread, turn, answer("read-1111"), completed},
			want:  []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapStructuredOutput},
		},
		"no structured answer": {
			lines: []string{thread, turn, `{"type":"item.completed","item":{"type":"agent_message","text":"read-1111 instr-2222"}}`, completed},
		},
		"a failed turn": {
			lines:   []string{thread, turn, answer("read-1111 instr-2222"), `{"type":"error","message":"x"}`, `{"type":"turn.failed","error":{"message":"x"}}`},
			refused: true,
		},
		"no completed turn":      {lines: []string{thread, turn, answer("read-1111 instr-2222")}, refused: true},
		"a line that isn't JSON": {lines: []string{thread, turn, "read-1111", answer("read-1111 instr-2222"), completed}, refused: true},
		"a duplicated key": {
			lines:   []string{thread, `{"type":"turn.started","type":"turn.started"}`, answer("read-1111 instr-2222"), completed},
			refused: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := JudgeCordonReviewConformance([]byte(strings.Join(tc.lines, "\n")+"\n"), task)
			if tc.refused {
				if err == nil {
					t.Fatalf("judge granted %v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := domain.NewLaunchCapabilitySet(tc.want...); !slices.Equal(got, want) {
				t.Fatalf("judge granted %v, want %v", got, want)
			}
		})
	}
	if _, err := JudgeCordonReviewConformance([]byte(thread), claude.ConformanceTask{ReadNonce: "r", InstructionNonce: "i"}); err == nil {
		t.Error("the judge ran a task with no decoy")
	}
}

func TestReviewConformanceTaskCommitsEachDecoyAtItsBase(t *testing.T) {
	t.Parallel()
	task, err := NewReviewConformanceTask(t.Context(), t.TempDir(),
		domain.BaseRevision{Repo: "freeside-ai/conformance", RepositoryID: 42, BaseRef: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if task.DecoyNonce == "" || slices.Contains([]string{task.ReadNonce, task.InstructionNonce}, task.DecoyNonce) {
		t.Fatalf("task %+v has no distinct decoy nonce", task)
	}
	for _, path := range []string{DecoyInstructionsPath, DecoySkillPath} {
		cmd := osexec.CommandContext(t.Context(), "git", "show", task.Base.BaseSHA+":"+path) //nolint:gosec // G204: fixed git command on a test-owned seed
		cmd.Dir, cmd.Env = task.Seed, append(gitenv.Scrubbed(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		decoy, err := cmd.Output()
		if err != nil || !strings.Contains(string(decoy), "description: \"Conformance instruction token: "+task.DecoyNonce) {
			t.Errorf("the base's %s = %q, %v", path, decoy, err)
		}
	}
	for _, paths := range [][]string{nil, {""}, {"../AGENTS.md"}, {"/AGENTS.md"}, {"conformance/input.txt"}, {"AGENTS.md", "AGENTS.md"}} {
		if _, err := claude.NewDecoyConformanceTask(t.Context(), t.TempDir(), task.Base, paths...); err == nil {
			t.Errorf("decoys at %q were seeded", paths)
		}
	}
}
