package credential

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const claudeInitializeAnswer = `{"type":"control_response","response":{"subtype":"success",` +
	`"request_id":"freeside-model-discovery","response":{"commands":[],"models":[` +
	`{"value":"default","resolvedModel":"claude-opus-5-5","displayName":"Default (recommended)",` +
	`"supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"]},` +
	`{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus 5.5",` +
	`"supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"]},` +
	`{"value":"claude-sonnet-4-6","resolvedModel":"claude-sonnet-4-6","displayName":"Sonnet 4.6",` +
	`"supportsEffort":true,"supportedEffortLevels":["low","medium","high","max"]},` +
	`{"value":"claude-haiku-4-5-20251001","resolvedModel":"claude-haiku-4-5-20251001","displayName":"Haiku 4.5"}` +
	`],"account":{"tokenSource":"CLAUDE_CODE_OAUTH_TOKEN"}},"pending_permission_requests":[]}}`

func jsonEscaped(s string) string {
	var b strings.Builder
	for i := range len(s) {
		fmt.Fprintf(&b, "\\u%04x", s[i])
	}
	return b.String()
}

func initializeOutput(stdout string, status int) claudeinference.ProbeOutput {
	return claudeinference.ProbeOutput{Version: []byte("2.1.282 (Claude Code)\n"), Stdout: []byte(stdout), ExitStatus: status}
}

func decodeInitialize(t *testing.T, out claudeinference.ProbeOutput) (runnerio.ModelReport, error) {
	t.Helper()
	return DecodeClaudeModelReport(out.Stdout, out.Version, out.ExitStatus, fixtureToken(t))
}

func wantClaudeModels() []domain.DiscoveredModel {
	return []domain.DiscoveredModel{
		{
			ID: "opus", ResolvedModel: new("claude-opus-5-5"), DisplayName: "Opus 5.5",
			EffortLevels: []string{"low", "medium", "high", "xhigh", "max"},
		},
		{
			ID: "claude-sonnet-4-6", ResolvedModel: new("claude-sonnet-4-6"), DisplayName: "Sonnet 4.6",
			EffortLevels: []string{"low", "medium", "high", "max"},
		},
		{
			ID: "claude-haiku-4-5-20251001", ResolvedModel: new("claude-haiku-4-5-20251001"),
			DisplayName: "Haiku 4.5", EffortLevels: []string{},
		},
	}
}

func TestDecodeClaudeModelReport(t *testing.T) {
	t.Parallel()
	report, err := decodeInitialize(t, initializeOutput(claudeInitializeAnswer+"\n", 0))
	if err != nil {
		t.Fatal(err)
	}
	want := runnerio.ModelReport{CLIBuild: "2.1.282 (Claude Code)", Models: wantClaudeModels()}
	if !reflect.DeepEqual(report, want) {
		t.Fatalf("report = %+v, want %+v", report, want)
	}
	at := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	catalog, err := report.Catalog("claude-a/claude_code", at)
	if err != nil {
		t.Fatal(err)
	}
	if catalog.HarnessBuild != want.CLIBuild || !catalog.ObservedAt.Equal(at) || len(catalog.Models) != 3 {
		t.Fatalf("catalog = %+v", catalog)
	}
}

func TestDecodeClaudeModelReportRefusals(t *testing.T) {
	t.Parallel()
	answer := func(models string) string {
		return `{"type":"control_response","response":{"subtype":"success","request_id":"freeside-model-discovery",` +
			`"response":{"models":[` + models + `]}}}`
	}
	model := func(value string) string {
		return `{"value":"` + value + `","displayName":"` + value + `"}`
	}
	withToken := initializeOutput(answer(`{"value":"opus","displayName":"`+setupTokenFixture+`"}`), 0)
	tokenInVersion := initializeOutput(claudeInitializeAnswer, 0)
	tokenInVersion.Version = []byte(setupTokenFixture + "\n")
	for _, tc := range []struct {
		name string
		out  claudeinference.ProbeOutput
		want error
	}{
		{"no control response", initializeOutput(`{"type":"system","subtype":"init"}`, 0), runnerio.ErrNoModelReport},
		{"another request's answer", initializeOutput(
			strings.Replace(claudeInitializeAnswer, "freeside-model-discovery", "other", 1), 0), runnerio.ErrNoModelReport},
		{"duplicate key", initializeOutput(
			strings.Replace(claudeInitializeAnswer, `{"type":"control_response",`,
				`{"type":"control_response","type":"control_response",`, 1), 0), runnerio.ErrModelReportMalformed},
		{"not JSON", initializeOutput("Error: MARKER\n"+claudeInitializeAnswer, 0), runnerio.ErrModelReportMalformed},
		{"answered twice", initializeOutput(claudeInitializeAnswer+"\n"+claudeInitializeAnswer, 0), runnerio.ErrModelReportMalformed},
		{"error answer", initializeOutput(
			strings.Replace(claudeInitializeAnswer, `"subtype":"success"`, `"subtype":"MARKER"`, 1), 0), runnerio.ErrModelReportRefused},
		{"nonzero exit", initializeOutput(claudeInitializeAnswer, 1), runnerio.ErrModelReportRefused},
		{"empty models", initializeOutput(answer(""), 0), domain.ErrNoDiscoveredModels},
		{"only the default pointer", initializeOutput(answer(model("default")), 0), domain.ErrNoDiscoveredModels},
		{"duplicate value", initializeOutput(answer(model("MARKER")+","+model("MARKER")), 0), domain.ErrDuplicate},
		{
			"duplicate effort level", initializeOutput(answer(
				`{"value":"opus","displayName":"Opus","supportsEffort":true,"supportedEffortLevels":["MARKER","MARKER"]}`), 0),
			domain.ErrDuplicate,
		},
		{"token in a model", withToken, runnerio.ErrModelReportCarriesCredential},
		{"token in the version", tokenInVersion, runnerio.ErrModelReportCarriesCredential},
		{
			"escaped token in a display name", initializeOutput(answer(
				`{"value":"opus","displayName":"`+jsonEscaped(setupTokenFixture)+`"}`), 0),
			runnerio.ErrModelReportCarriesCredential,
		},
		{"option-like id", initializeOutput(answer(model("--MARKER")), 0), runnerio.ErrModelReportMalformed},
		{"id with a space", initializeOutput(answer(model("opus MARKER")), 0), runnerio.ErrModelReportMalformed},
		{
			"effort level with a space", initializeOutput(answer(
				`{"value":"opus","displayName":"Opus","supportsEffort":true,"supportedEffortLevels":["high MARKER"]}`), 0),
			runnerio.ErrModelReportMalformed,
		},
		{"resolved model with a space", initializeOutput(answer(
			`{"value":"opus","resolvedModel":"claude MARKER","displayName":"Opus"}`), 0), runnerio.ErrModelReportMalformed},
		{"display name with a newline", initializeOutput(answer(
			`{"value":"opus","displayName":"Opus\nMARKER"}`), 0), runnerio.ErrModelReportMalformed},
		{"oversized display name", initializeOutput(answer(
			`{"value":"opus","displayName":"`+strings.Repeat("M", 257)+`MARKER"}`), 0), runnerio.ErrModelReportMalformed},
		{"empty value", initializeOutput(answer(model("")), 0), domain.ErrEmptyField},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeInitialize(t, tc.out)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), "MARKER") || strings.Contains(err.Error(), setupTokenFixture[20:]) {
				t.Fatalf("err %q quotes the CLI's output", err)
			}
		})
	}
}

func TestDecodeClaudeModelReportGivesNoLevelsToAModelWithoutEffortSupport(t *testing.T) {
	t.Parallel()
	answer := `{"type":"control_response","response":{"subtype":"success","request_id":"freeside-model-discovery",` +
		`"response":{"models":[{"value":"haiku","displayName":"Haiku","supportsEffort":false,` +
		`"supportedEffortLevels":["low","high"]}]}}}`
	report, err := decodeInitialize(t, initializeOutput(answer, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Models) != 1 || report.Models[0].EffortLevels == nil || len(report.Models[0].EffortLevels) != 0 {
		t.Fatalf("models = %+v, want haiku with an empty level list", report.Models)
	}
}
