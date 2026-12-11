package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestLiveProbeLineup(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_WARD_LIVE_TEST=1; requires Apple container, pinned images, and provider credentials; see daemon/README.md")
	}
	required := func(name string) string {
		t.Helper()
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is required", name)
		}
		return value
	}
	token, err := runnerio.NewSetupToken([]byte(required("CLAUDE_CODE_OAUTH_TOKEN")))
	if err != nil {
		t.Fatal("CLAUDE_CODE_OAUTH_TOKEN is not a setup token")
	}
	claudeModel := required("FREESIDE_PROBE_LINEUP_CLAUDE_MODEL")
	codexModel := required("FREESIDE_WARD_CODEX_REVIEW_MODEL")
	reviewAuth := required("FREESIDE_WARD_CODEX_REVIEW_AUTH")
	var settings loadedDeputySettings
	settings.Review.InputRoot, settings.Review.AuthSnapshot = filepath.Dir(reviewAuth), reviewAuth
	settings.Review.AuthMode = runnerio.CodexAuthSubscription
	settings.Judgment.ClaudeBin = required("FREESIDE_JUDGMENT_CLI")
	settings.Judgment.ClaudeSHA256 = required("FREESIDE_JUDGMENT_CLI_SHA256")
	bin, err := exec.LookPath("container")
	if err != nil {
		t.Fatal(err)
	}
	prober := &productionLineupProber{
		settings: &settings, runtime: ward.NewCLIRuntime(bin), now: time.Now, token: &token,
	}
	claudeReview := settings
	claudeReview.Review.InputRoot = t.TempDir()
	claudeReview.Review.AuthSnapshot = filepath.Join(claudeReview.Review.InputRoot, "setup-token")
	claudeReview.Review.AuthMode = runnerio.CodexAuthSetupToken
	if err := os.WriteFile(claudeReview.Review.AuthSnapshot, []byte(token.Reveal()), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeReviewProber := &productionLineupProber{
		settings: &claudeReview, runtime: ward.NewCLIRuntime(bin), now: time.Now, token: &token,
	}
	claudeImage := required("FREESIDE_WARD_CLAUDE_AGENT_IMAGE")
	for name, probe := range map[string]struct {
		call   lineupCall
		prober *productionLineupProber
	}{
		"claude_writer": {lineupCall{
			Roles: []domain.RoleName{domain.RoleImplementer}, Surface: lineupSurfaceAgentImage,
			Harness: domain.HarnessClientClaudeCode, Image: claudeImage,
			Model: claudeModel, RequestedEffort: domain.EffortHigh, NativeEffort: "high",
			PinnedBuild: agentbaseline.ClaudeCodeHarnessBuild,
		}, prober},
		"codex_reviewer": {lineupCall{
			Roles: []domain.RoleName{domain.RoleReviewer}, Surface: lineupSurfaceReviewImage,
			Harness: domain.HarnessClientCodexCLI, Image: required("FREESIDE_WARD_CODEX_AGENT_IMAGE"),
			Model: codexModel, RequestedEffort: domain.EffortHigh, NativeEffort: "high",
			PinnedBuild: agentbaseline.CodexHarnessBuild,
		}, prober},
		"claude_reviewer": {lineupCall{
			Roles: []domain.RoleName{domain.RoleReviewer}, Surface: lineupSurfaceReviewImage,
			Harness: domain.HarnessClientClaudeCode, Image: claudeImage,
			Model: claudeModel, RequestedEffort: domain.EffortHigh, NativeEffort: "high",
			PinnedBuild: agentbaseline.ClaudeCodeHarnessBuild,
		}, claudeReviewProber},
		"judgment": {lineupCall{
			Roles: judgmentProbeRoles(), Surface: lineupSurfaceJudgmentBinary,
			Harness: domain.HarnessClientClaudeCode, Model: claudeModel,
			RequestedEffort: domain.EffortHigh, NativeEffort: "high",
			PinnedBuild: agentbaseline.ClaudeCallHarnessBuild,
		}, prober},
	} {
		call, prober := probe.call, probe.prober
		t.Run(name, func(t *testing.T) {
			record := probeLineup(t.Context(), []lineupCall{call}, prober, "", "live", time.Now().UTC())
			entry := record.Calls[0]
			t.Logf("%s: verdict %s, build %v, usage %s", call.Surface, entry.Verdict,
				derefOr(entry.ObservedBuild, "unknown"), formatLineupUsage(entry.Usage))
			if !record.Passed {
				t.Fatalf("%s did not pass: %s", call.Surface, derefOr(entry.Refusal, ""))
			}
		})
	}
}

func derefOr(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

func formatLineupUsage(usage ward.LineupProbeUsage) string {
	count := func(value *int64) string {
		if value == nil {
			return "unreported"
		}
		return strconv.FormatInt(*value, 10)
	}
	return "input " + count(usage.InputTokens) + ", output " + count(usage.OutputTokens) +
		", cost_usd " + derefOr(usage.CostUSD, "unreported")
}
