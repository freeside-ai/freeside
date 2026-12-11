package runnerio

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestPromptFileValidationAndLegacyEncoding(t *testing.T) {
	t.Parallel()
	hs := testHandoffSpec()
	body, err := json.Marshal(hs)
	if err != nil || bytes.Contains(body, []byte("PromptFile")) {
		t.Fatal("legacy handoff encoding acquired a prompt field")
	}
	for _, data := range [][]byte{nil, {0xff}, bytes.Repeat([]byte("x"), MaxPromptFileBytes+1)} {
		if NewPromptFile(data).Validate() == nil {
			t.Fatal("invalid prompt accepted")
		}
	}
	prompt := NewPromptFile([]byte("prompt"))
	copy := prompt.Clone()
	copy.Body[0] = 'X'
	if copy.Validate() == nil || prompt.Validate() != nil {
		t.Fatal("prompt cloning or digest validation failed")
	}
	hs.Agent.PromptFile = prompt
	if hs.Validate() == nil {
		t.Fatal("state-free launch accepted prompt without journal topology")
	}
}

func TestComposeClaudeInstructionsChargesEveryScopeAgainstOneBudgetBeforeTheBundleCheck(t *testing.T) {
	t.Parallel()
	snapshot := t.TempDir()
	part := strings.Repeat("x", int(domain.MaxVendorInstructionBytes/2)+1)
	writeInstructionFixture(t, snapshot, "CLAUDE.md", part)
	writeInstructionFixture(t, snapshot, "service/CLAUDE.md", part)
	_, _, err := ComposeClaudeBundle(snapshot, VendorInstructions{})
	if err == nil || !strings.Contains(err.Error(), errInstructionBudget.Error()) {
		t.Fatalf("composeClaudeInstructions = %v, want the read budget to refuse the second scope", err)
	}
}
