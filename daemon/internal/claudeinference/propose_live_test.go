package claudeinference

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

func TestProposeSiteLive(t *testing.T) {
	if os.Getenv("FREESIDE_JUDGMENT_PROPOSE_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_JUDGMENT_PROPOSE_LIVE_TEST=1 with a pinned CLI and a real setup token; see daemon/README.md")
	}
	required := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is required", name)
		}
		return value
	}
	optional := func(name, fallback string) string {
		if value := os.Getenv(name); value != "" {
			return value
		}
		return fallback
	}
	pinned := required("FREESIDE_JUDGMENT_CLI")
	pinnedSum := required("FREESIDE_JUDGMENT_CLI_SHA256")
	token := inference.Secret(required("CLAUDE_CODE_OAUTH_TOKEN"))
	runs, err := strconv.Atoi(optional("FREESIDE_JUDGMENT_PROPOSE_RUNS", "5"))
	if err != nil || runs < 1 {
		t.Fatal("FREESIDE_JUDGMENT_PROPOSE_RUNS must be a positive count")
	}
	if _, err := New(Config{Binary: pinned, SHA256: pinnedSum}); err != nil {
		t.Fatal(err)
	}
	req := proposeLiveRequest(t, optional("FREESIDE_JUDGMENT_PROPOSE_MODEL", "claude-opus-5-5"), optional("FREESIDE_JUDGMENT_PROPOSE_EFFORT", "medium"))

	capture := t.TempDir()
	stdout, stderr := filepath.Join(capture, "stdout"), filepath.Join(capture, "stderr")
	wrapper := filepath.Join(t.TempDir(), "cli")
	body := []byte("#!/bin/sh\n" + shellQuote(pinned) + ` "$@" >` + shellQuote(stdout) + " 2>" + shellQuote(stderr) +
		"\nstatus=$?\ncat " + shellQuote(stdout) + "\nexit $status\n")
	execfixture.Write(t, wrapper, body, 0o700)
	sum := sha256.Sum256(body)
	driver, err := New(Config{Binary: wrapper, SHA256: hex.EncodeToString(sum[:])})
	if err != nil {
		t.Fatal(err)
	}

	var causes []string
	for run := 1; run <= runs; run++ {
		for _, path := range []string{stdout, stderr} {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		got, err := driver.Complete(t.Context(), req, token)
		shape := completionShape(readCapture(t, stdout))
		if err == nil {
			t.Logf("run %d answered %s (%s)", run, got.Output, shape)
			continue
		}
		var failure *inference.DriverFailure
		cause := "unnamed"
		if errors.As(err, &failure) {
			cause = string(failure.Cause)
		}
		causes = append(causes, cause)
		t.Logf("run %d failed: %s (%s)", run, cause, shape)
		if cause == string(inference.DriverCauseCLIExitFailed) {
			t.Logf("run %d stderr: %q", run, redactToken(readCapture(t, stderr), token))
		}
	}
	if len(causes) > 0 {
		t.Fatalf("%d of %d propose calls failed: %s", len(causes), runs, strings.Join(causes, ", "))
	}
}

func proposeLiveRequest(t *testing.T, model, effort string) inference.Request {
	t.Helper()
	read := func(path string) string {
		b, err := os.ReadFile(path) //nolint:gosec // G304: fixed paths in this repository.
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	fixture := func(name string) string { return read(filepath.Join("testdata", "propose_live", name)) }
	site := inference.PublicationAuthorProposeSite(inference.Budget{})
	fields := map[string]string{
		"target_repository":    "freeside-ai/freeside",
		"target_visibility":    string(inference.RepositoryPublic),
		"source_issue_ref":     "https://github.com/freeside-ai/freeside/issues/3081",
		"source_visibility":    string(inference.RepositoryPublic),
		"verification_outcome": "Verification passed: every step of the approved recipe succeeded.",
		"review_outcome":       "The routed review returned a clean pass.",
		"source_issue_title":   strings.TrimSpace(fixture("issue_title.txt")),
		"source_issue_body":    fixture("issue_body.md"),
		"diff":                 fixture("candidate.diff"),
		"pr_template":          fixture("pr_template.md"),
		"instruction_snapshot": fixture("instruction_snapshot.md"),
		"evidence_refs":        "[]",
	}
	if len(fields) != len(site.Fields) {
		t.Fatalf("fixture has %d fields, the site allows %d", len(fields), len(site.Fields))
	}
	return inference.Request{
		SiteID: site.ID, Fields: fields, MaxOutput: site.MaxOutputBytes, MaxComputeUnits: site.MaxComputeUnits,
		RolePrompt: []byte(read(filepath.Join("..", "..", "..", "prompts", "publication-author.md"))),
		Model:      model, NativeEffort: effort,
	}
}

func redactToken(text string, token inference.Secret) string {
	return setupTokenShape.ReplaceAllString(strings.ReplaceAll(text, token.Reveal(), "[token]"), "[token]")
}

var setupTokenShape = regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]*`)

func readCapture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: this test's own capture file.
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func completionShape(stdout string) string {
	var c struct {
		Type    string                     `json:"type"`
		Subtype string                     `json:"subtype"`
		IsError *bool                      `json:"is_error"`
		Turns   int                        `json:"num_turns"`
		Stop    *string                    `json:"stop_reason"`
		Result  string                     `json:"result"`
		Denials []json.RawMessage          `json:"permission_denials"`
		Usage   map[string]json.RawMessage `json:"usage"`
		Models  map[string]json.RawMessage `json:"modelUsage"`
	}
	if err := json.Unmarshal([]byte(stdout), &c); err != nil {
		return "stdout is not one JSON completion, " + strconv.Itoa(len(stdout)) + " bytes"
	}
	models := make([]string, 0, len(c.Models))
	for name := range c.Models {
		models = append(models, name)
	}
	isError, stop := "absent", "absent"
	if c.IsError != nil {
		isError = strconv.FormatBool(*c.IsError)
	}
	if c.Stop != nil {
		stop = *c.Stop
	}
	return "type=" + c.Type + " subtype=" + c.Subtype + " is_error=" + isError + " num_turns=" + strconv.Itoa(c.Turns) +
		" stop_reason=" + stop + " denials=" + strconv.Itoa(len(c.Denials)) +
		" output_tokens=" + string(c.Usage["output_tokens"]) + " server_tool_use=" + string(c.Usage["server_tool_use"]) +
		" models=" + strings.Join(models, ",") + " answer_bytes=" + strconv.Itoa(len(c.Result)) + " answer=" + strconv.Quote(c.Result)
}
