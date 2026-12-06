package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestFreshCredentialNeedsAnotherEnrollmentOrALaterGeneration(t *testing.T) {
	t.Parallel()
	failed := failedAlternateFacts{enrollment: "claude-main/claude_code", generation: 3}
	if failed.freshCredential("claude-main/claude_code", domain.EnrollmentGeneration{Ordinal: 3}) {
		t.Error("the failed generation of the failed enrollment counted as fresh")
	}
	if !failed.freshCredential("claude-main/claude_code", domain.EnrollmentGeneration{Ordinal: 4}) {
		t.Error("a later generation of the failed enrollment did not count as fresh")
	}
	if !failed.freshCredential("claude-second/claude_code", domain.EnrollmentGeneration{Ordinal: 3}) {
		t.Error("another enrollment did not count as fresh")
	}
}

func TestLineupServesAnUncataloguedEnrollmentOnlyOnTheLineupsClient(t *testing.T) {
	t.Parallel()
	enrollment := domain.ClientEnrollment{ID: "codex-main/codex_cli", HarnessClient: domain.HarnessClientCodexCLI}
	line := domain.LineupSelection{Names: domain.AgentSelectionNames{
		Enrollment: "codex-main/codex_cli", Model: "gpt-5.5", Effort: "high",
	}}
	if !lineupServes(enrollment, nil, line, domain.HarnessClientCodexCLI) {
		t.Fatal("an uncatalogued enrollment on the lineup's own client was refused")
	}
	if lineupServes(enrollment, nil, line, domain.HarnessClientClaudeCode) {
		t.Fatal("an uncatalogued enrollment on another client than the lineup's was served")
	}
}
