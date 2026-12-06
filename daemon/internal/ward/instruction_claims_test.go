package ward

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestComposeClaudeInstructionsRefusesAnImportIntoGitMetadataThatExists(t *testing.T) {
	t.Parallel()
	snapshot := t.TempDir()
	writeInstructionFixture(t, snapshot, ".git/config", "[core]\n")
	writeInstructionFixture(t, snapshot, "CLAUDE.md", "@.git/config\n")
	_, _, err := composeClaudeInstructions(HandoffSpec{}, &runState{seedSnapshotDir: snapshot})
	if !errors.Is(err, ErrConformance) || errors.Is(err, errInstructionImportUnresolved) {
		t.Fatalf("composeClaudeInstructions = %v, want a fatal git-metadata refusal", err)
	}
}

func TestComposeClaudeInstructionsChargesEveryScopeAgainstOneBudgetBeforeTheBundleCheck(t *testing.T) {
	t.Parallel()
	snapshot := t.TempDir()
	part := strings.Repeat("x", int(domain.MaxVendorInstructionBytes/2)+1)
	writeInstructionFixture(t, snapshot, "CLAUDE.md", part)
	writeInstructionFixture(t, snapshot, "service/CLAUDE.md", part)
	_, _, err := composeClaudeInstructions(HandoffSpec{}, &runState{seedSnapshotDir: snapshot})
	if err == nil || !strings.Contains(err.Error(), errInstructionBudget.Error()) {
		t.Fatalf("composeClaudeInstructions = %v, want the read budget to refuse the second scope", err)
	}
}

func TestInstructionObserverAttestsExactlyTheBundleOrAnEmptyOverlay(t *testing.T) {
	t.Parallel()
	script := instructionObserverScript("nonce")
	file := shellQuote(instructionVolumeTarget + "/" + instructionFileName)
	for _, required := range []string{
		"if [ -f " + file + " ] && [ ! -L " + file + " ]; then p=yes;",
		"-mindepth 1 -maxdepth 1 -print",
		`{ [ "$p" = yes ] && [ "$n" = 1 ]; }`,
		`{ [ "$p" = no ] && [ "$n" = 0 ]; }`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("instruction observer omits %q: %s", required, script)
		}
	}
}
