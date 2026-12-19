package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/ward/claudetest"
)

func TestPinnedClaudePromptStdinLive(t *testing.T) {
	if os.Getenv("FREESIDE_PROMPT_STDIN_LIVE") != "1" {
		t.Skip("set FREESIDE_PROMPT_STDIN_LIVE=1, FREESIDE_PROMPT_IMAGE, FREESIDE_RIG_ACQUISITION and FREESIDE_STATE_DIR; requires a held rig and a cached image at the pinned Claude version")
	}
	fixture, err := os.ReadFile("testdata/prompt_stdin_probe.cjs")
	if err != nil {
		t.Fatal(err)
	}
	prompt := []byte(strings.Repeat("Synthetic UTF-8 α ' $() \\n\n", 2500) + "end")
	sum := sha256.Sum256(prompt)
	command := agentCommandWithInput("< '/probe/prompt.txt'", "24a8a5f8-fc85-439f-bf98-002ea19ca53e", domain.InvocationID("inv-prompt-probe"), nil, "", "", "")[2]
	_, command, ok := strings.Cut(command, "setpriv --reuid=")
	if !ok {
		t.Fatal("production privilege drop missing")
	}
	command, _, ok = strings.Cut(command, "> "+shellQuote(launchTranscriptPath))
	if !ok {
		t.Fatal("production transcript redirect missing")
	}
	command = "setpriv --reuid=" + strings.ReplaceAll(command, shellQuote(instructionBundlePath), "'/probe/instructions.txt'")
	config, err := json.Marshal(struct {
		Digest  string `json:"digest"`
		Command string `json:"command"`
	}{hex.EncodeToString(sum[:]), command})
	if err != nil {
		t.Fatal(err)
	}
	output := runNetworklessClaudeProbe(t, map[string][]byte{"probe.cjs": fixture, "prompt.txt": prompt, "config.json": config})
	if !strings.Contains(string(output), `"passed":true`) {
		t.Fatalf("synthetic probe failed: %s", output)
	}
	t.Log(strings.TrimSpace(string(output)))
}

func runNetworklessClaudeProbe(t *testing.T, input map[string][]byte) []byte {
	t.Helper()
	return claudetest.RunNetworklessProbe(t, input)
}
