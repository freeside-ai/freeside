package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	probeClaudeRefusedModel = `{"type":"result","is_error":true,"result":"API Error: 400 {\"type\":\"error\",` +
		`\"error\":{\"type\":\"invalid_request_error\",\"message\":\"claude-fable-5-1 is not available in this ` +
		`version of Claude Code: version 2.1.251 or newer is required\"}}","modelUsage":{}}`
	probeCodexRefusedModel = `{"type":"turn.started"}` + "\n" +
		`{"type":"turn.failed","error":{"message":"{\"detail\":\"The 'gpt-6.1-sol' model is not supported ` +
		`when using Codex with a ChatGPT account.\"}"}}` + "\n"
	probeClaudeRefusedEffort = `{"type":"result","is_error":true,` +
		`"result":"API Error: 400 effort 'max' is not supported by this model","modelUsage":{}}`
)

func probeClaudePass(model string) string {
	return `{"type":"result","is_error":false,"result":"OK","total_cost_usd":0.0213,` +
		`"usage":{"input_tokens":9,"output_tokens":4},"modelUsage":{"` + model + `":{"outputTokens":4}}}`
}

func probeClaudeWriterPass(model string) string {
	return `{"type":"system","subtype":"init","model":"` + model + `"}` + "\n" +
		`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"",` +
		`"structured_output":{"answer":"OK"},"total_cost_usd":0.0213,` +
		`"usage":{"input_tokens":9,"output_tokens":4},"modelUsage":{"` + model + `":{"outputTokens":4}}}` + "\n"
}

func probeClaudeJudgmentPass(model string, turns string) string {
	return `{"type":"result","subtype":"success","is_error":false,"num_turns":` + turns + `,"stop_reason":"end_turn",` +
		`"result":"{\"answer\":\"OK\"}","permission_denials":[],"total_cost_usd":0.0213,` +
		`"usage":{"input_tokens":9,"output_tokens":4,"server_tool_use":{"web_search_requests":0}},` +
		`"modelUsage":{"` + model + `":{"outputTokens":4,"webSearchRequests":0}}}`
}

const (
	probeCodexPass = `{"type":"turn.started"}` + "\n" +
		`{"type":"turn.completed","usage":{"input_tokens":3100,"output_tokens":5}}` + "\n"
	probeCodexFindings = `{"findings":[]}`
)

type fakeLineupProber struct {
	outputs map[string]ward.LineupProbeOutput
	errs    map[string]error
	calls   []lineupCall
}

func fakeProbeKey(surface lineupSurface, model string) string { return string(surface) + "/" + model }

func (f *fakeLineupProber) probe(_ context.Context, call lineupCall) (ward.LineupProbeOutput, error) {
	f.calls = append(f.calls, call)
	key := fakeProbeKey(call.Surface, call.Model)
	if err, ok := f.errs[key]; ok {
		return ward.LineupProbeOutput{}, err
	}
	out, ok := f.outputs[key]
	if !ok {
		return ward.LineupProbeOutput{}, errors.New("fake prober has no output for " + key)
	}
	return out, nil
}

func probeLineupSettings(t *testing.T, judgment bool) loadedDeputySettings {
	t.Helper()
	settings := deputySettingsFixture(t)
	settings["writers"] = map[string]any{
		"specifier":   map[string]any{"model": "claude-fable-5-1", "effort": "high"},
		"implementer": map[string]any{"model": "claude-opus-5-5", "effort": "max"},
		"remediator":  map[string]any{"model": "claude-opus-5-5", "effort": "max"},
	}
	settings["review"].(map[string]any)["model"] = "gpt-6.1-sol"
	settings["review"].(map[string]any)["effort"] = "max"
	if judgment {
		settings["judgment"] = map[string]any{
			"claude_bin": "/opt/claude/bin/claude", "claude_sha256": strings.Repeat("e", 64),
			"model": "claude-sonnet-5-5", "effort": "medium", "publication_author_prompt": "/prompts/author.md",
		}
	}
	path, _ := writeDeputySettings(t, settings, 0o600)
	loaded, err := loadDeputySettings(path)
	if err != nil {
		t.Fatal(err)
	}
	return loaded
}

var probeLineupTime = time.Date(2026, 10, 23, 18, 30, 0, 0, time.UTC)

func passingLineupProber() *fakeLineupProber {
	claudeVersion := []byte("2.1.319 (Claude Code)\n")
	return &fakeLineupProber{outputs: map[string]ward.LineupProbeOutput{
		fakeProbeKey(lineupSurfaceAgentImage, "claude-fable-5-1"): {
			Version: claudeVersion, Stdout: []byte(probeClaudeWriterPass("claude-fable-5-1[1m]")),
		},
		fakeProbeKey(lineupSurfaceAgentImage, "claude-opus-5-5"): {
			Version: claudeVersion, Stdout: []byte(probeClaudeWriterPass("claude-opus-5-5")),
		},
		fakeProbeKey(lineupSurfaceReviewImage, "gpt-6.1-sol"): {
			Version: []byte("codex-cli 0.162.1\n"), Stdout: []byte(probeCodexPass), Result: []byte(probeCodexFindings),
		},
		fakeProbeKey(lineupSurfaceJudgmentBinary, "claude-sonnet-5-5"): {
			Version: []byte("2.1.267 (Claude Code)\n"), Stdout: []byte(probeClaudeJudgmentPass("claude-sonnet-5-5", "1")),
		},
	}}
}

func TestProbeLineupRecordGolden(t *testing.T) {
	t.Parallel()
	settings := probeLineupSettings(t, true)
	settings.Digest = domain.Digest("sha256:" + strings.Repeat("f", 64))
	calls, err := lineupCalls(&settings)
	if err != nil {
		t.Fatal(err)
	}
	prober := passingLineupProber()
	record := probeLineup(t.Context(), calls, prober, settings.Digest, "freesided 0.0.0-test", probeLineupTime)
	if !record.Passed {
		t.Fatalf("record failed: %+v", record)
	}
	for _, call := range record.Calls {
		if !call.Surface.valid() || !call.Verdict.valid() {
			t.Fatalf("call carries an invalid enum: %+v", call)
		}
	}
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "lineup_probe_record", append(body, '\n'))
}

func TestProbeLineupFailsAndNamesEachRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		key          string
		out          ward.LineupProbeOutput
		wantVerdict  lineupVerdict
		wantFailLine string
	}{
		{
			name: "refused claude writer model", key: fakeProbeKey(lineupSurfaceAgentImage, "claude-fable-5-1"),
			out: ward.LineupProbeOutput{
				Version: []byte("2.1.240 (Claude Code)\n"), Stdout: []byte(probeClaudeRefusedModel), ExitStatus: 1,
			},
			wantVerdict: lineupVerdictRefused,
			wantFailLine: `refused [specifier]: model "claude-fable-5-1" at effort "high" (sent "high") on 2.1.240 (Claude Code): ` +
				"API Error: 400",
		},
		{
			name: "refused codex reviewer model", key: fakeProbeKey(lineupSurfaceReviewImage, "gpt-6.1-sol"),
			out: ward.LineupProbeOutput{
				Version: []byte("codex-cli 0.162.1\n"), Stdout: []byte(probeCodexRefusedModel), ExitStatus: 1,
			},
			wantVerdict: lineupVerdictRefused,
			wantFailLine: `refused [reviewer]: model "gpt-6.1-sol" at effort "max" (sent "xhigh") on codex-cli 0.162.1: ` +
				"{\"detail\":\"The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account.\"}",
		},
		{
			name: "refused effort", key: fakeProbeKey(lineupSurfaceAgentImage, "claude-opus-5-5"),
			out: ward.LineupProbeOutput{
				Version: []byte("2.1.319 (Claude Code)\n"), Stdout: []byte(probeClaudeRefusedEffort), ExitStatus: 1,
			},
			wantVerdict: lineupVerdictRefused,
			wantFailLine: `refused [implementer remediator]: model "claude-opus-5-5" at effort "max" (sent "max") ` +
				"on 2.1.319 (Claude Code): API Error: 400 effort 'max' is not supported by this model",
		},
		{
			name: "flat writer answer", key: fakeProbeKey(lineupSurfaceAgentImage, "claude-fable-5-1"),
			out: ward.LineupProbeOutput{
				Version: []byte("2.1.319 (Claude Code)\n"), Stdout: []byte(probeClaudePass("claude-fable-5-1[1m]")),
			},
			wantVerdict: lineupVerdictRefused,
			wantFailLine: `refused [specifier]: model "claude-fable-5-1" at effort "high" (sent "high") ` +
				"on 2.1.319 (Claude Code): structured output: decode specifier transcript: unsuccessful result record",
		},
		{
			name: "writer answer after a prose preamble", key: fakeProbeKey(lineupSurfaceAgentImage, "claude-fable-5-1"),
			out: ward.LineupProbeOutput{
				Version: []byte("2.1.319 (Claude Code)\n"),
				Stdout:  []byte("Here is the answer.\n" + probeClaudeWriterPass("claude-fable-5-1[1m]")),
			},
			wantVerdict:  lineupVerdictRefused,
			wantFailLine: "on 2.1.319 (Claude Code): structured output: decode specifier transcript line 1",
		},
		{
			name: "codex reviewer with no last message", key: fakeProbeKey(lineupSurfaceReviewImage, "gpt-6.1-sol"),
			out: ward.LineupProbeOutput{
				Version: []byte("codex-cli 0.162.1\n"), Stdout: []byte(probeCodexPass),
			},
			wantVerdict: lineupVerdictRefused,
			wantFailLine: `refused [reviewer]: model "gpt-6.1-sol" at effort "max" (sent "xhigh") on codex-cli 0.162.1: ` +
				"structured output: Codex review returned malformed structured output",
		},
		{
			name: "judgment answer over two turns", key: fakeProbeKey(lineupSurfaceJudgmentBinary, "claude-sonnet-5-5"),
			out: ward.LineupProbeOutput{
				Version: []byte("2.1.267 (Claude Code)\n"), Stdout: []byte(probeClaudeJudgmentPass("claude-sonnet-5-5", "2")),
			},
			wantVerdict:  lineupVerdictRefused,
			wantFailLine: "on 2.1.267 (Claude Code): structured output: the judgment completion failed its decode: completion_turns",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := probeLineupSettings(t, true)
			calls, err := lineupCalls(&settings)
			if err != nil {
				t.Fatal(err)
			}
			prober := passingLineupProber()
			prober.outputs[tc.key] = tc.out
			record := probeLineup(t.Context(), calls, prober, settings.Digest, "test", probeLineupTime)
			if record.Passed {
				t.Fatal("record passed with a refused call")
			}
			if len(prober.calls) != len(calls) {
				t.Fatalf("probed %d of %d calls; a refusal must not stop the rest", len(prober.calls), len(calls))
			}

			stateRoot := t.TempDir()
			var stdout, stderr bytes.Buffer
			err = reportLineupProbe(stateRoot, record, &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), "1 of 4 lineup calls failed") {
				t.Fatalf("err = %v; want one failed call named", err)
			}
			if !strings.Contains(stderr.String(), tc.wantFailLine) {
				t.Fatalf("stderr = %q\nwant a line containing %q", stderr.String(), tc.wantFailLine)
			}
			written := readLineupProbeRecord(t, stateRoot)
			if !bytes.Equal(written, stdout.Bytes()) {
				t.Fatal("the record printed differs from the record written")
			}
			var decoded lineupProbeRecord
			if err := json.Unmarshal(written, &decoded); err != nil {
				t.Fatal(err)
			}
			failed := 0
			for _, call := range decoded.Calls {
				if call.Verdict != lineupVerdictPass {
					failed++
					if call.Verdict != tc.wantVerdict || call.Refusal == nil || call.ObservedBuild == nil {
						t.Fatalf("failed call = %+v", call)
					}
				}
			}
			if failed != 1 || decoded.Passed {
				t.Fatalf("decoded record = %+v", decoded)
			}
		})
	}
}

func readLineupProbeRecord(t *testing.T, stateRoot string) []byte {
	t.Helper()
	path := filepath.Join(stateRoot, lineupProbeRecordName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("%s has mode %04o; want 0600", lineupProbeRecordName, perm)
	}
	body, err := os.ReadFile(path) //nolint:gosec // G304: the test's own temp directory.
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestParseProbeLineupConfig(t *testing.T) {
	t.Parallel()
	if _, err := parseProbeLineupConfig([]string{"-root", "relative"}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted a relative -root")
	}
	if _, err := parseProbeLineupConfig([]string{"-root", "/r", "extra"}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted a positional argument")
	}
	cfg, err := parseProbeLineupConfig([]string{"-root", "/r"}, &bytes.Buffer{})
	if err != nil || cfg.ContainerBin != "container" || cfg.RigTokenFile != "" || cfg.ReviewCredentialOnly {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
	cfg, err = parseProbeLineupConfig([]string{"-root", "/r", "-review-credential-only"}, &bytes.Buffer{})
	if err != nil || !cfg.ReviewCredentialOnly {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
	if _, err := parseProbeLineupConfig(
		[]string{"-root", "/r", "-review-credential-only", "-rig-token-file", "/r/rig"}, &bytes.Buffer{},
	); err == nil || !strings.Contains(err.Error(), "-rig-token-file") {
		t.Fatalf("err = %v; want the -rig-token-file refusal", err)
	}
}

func TestLineupProbeRecordLeavesTheManifestUnchanged(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	stateRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rigPath := args[slices.Index(args, "-rig-token-file")+1]
	var rig daemoncompose.RigHoldOutput
	body, err := os.ReadFile(rigPath) //nolint:gosec // G304: the fixture's own temp file.
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &rig); err != nil {
		t.Fatal(err)
	}
	rig.Manifest.Resources.StateRoot = stateRoot
	rig.Manifest.Resources.DatabasePath = filepath.Join(stateRoot, "freeside.db")
	if body, err = json.Marshal(rig); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rigPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := parsePreflightConfig(args, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TaskPath, cfg.PolicyPath, cfg.PublicationPath = "", "", ""
	cfg.ProjectID = "proj-launch"
	cfg.Launch = true
	cfg.SettingsDigest = domain.Digest("sha256:" + strings.Repeat("5", 64))
	compose := func() []byte {
		t.Helper()
		manifest, err := composePreflight(t.Context(), cfg, environment,
			time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23")
		if err != nil {
			t.Fatal(err)
		}
		if manifest.Status != compositionPassed {
			t.Fatalf("launch manifest status %s: %+v", manifest.Status, manifest.Checks)
		}
		body, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	without := compose()

	settings := probeLineupSettings(t, true)
	calls, err := lineupCalls(&settings)
	if err != nil {
		t.Fatal(err)
	}
	prober := passingLineupProber()
	prober.outputs[fakeProbeKey(lineupSurfaceReviewImage, "gpt-6.1-sol")] = ward.LineupProbeOutput{
		Stdout: []byte(probeCodexRefusedModel), ExitStatus: 1,
	}
	record := probeLineup(t.Context(), calls, prober, settings.Digest, "test", probeLineupTime)
	if err := reportLineupProbe(stateRoot, record, io.Discard, io.Discard); err == nil {
		t.Fatal("a refused reviewer passed the probe")
	}
	readLineupProbeRecord(t, stateRoot)

	if with := compose(); !bytes.Equal(without, with) {
		t.Fatalf("a failed lineup-probe.json changed the launch manifest:\nwithout:\n%s\nwith:\n%s", without, with)
	}
}

func TestProbeLineupRefusesWhileADaemonHoldsTheRoot(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stateRoot := filepath.Join(root, "daemon")
	if err := os.Mkdir(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	_, body := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	paths := newDeputyPaths(stateRoot)
	if err := os.WriteFile(paths.Settings, body, 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := daemonlock.Acquire(paths.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	err = runProbeLineupCommand(t.Context(), []string{"-root", root, "-container-bin", "/nonexistent/container"},
		io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "a daemon holds this root") {
		t.Fatalf("err = %v; want the held-lock refusal", err)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, lineupProbeRecordName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused probe wrote %s: %v", lineupProbeRecordName, err)
	}
}

func TestProbeLineupReviewCredentialOnly(t *testing.T) {
	t.Parallel()
	const refreshToken = "synthetic-refresh-token-3967"
	for _, tc := range []struct {
		name        string
		claude      bool
		expiresIn   time.Duration
		wantErr     string
		wantChecked bool
	}{
		{name: "an hour short", expiresIn: 30 * time.Minute, wantErr: "under the lifetime floor of 1h0m0s"},
		{name: "enough lifetime", expiresIn: 3 * time.Hour, wantChecked: true},
		{name: "missing snapshot", wantErr: "is not usable: input is not a regular file"},
		{name: "claude reviewer", claude: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			stateRoot := filepath.Join(root, "daemon")
			reviewRoot := filepath.Join(root, "review")
			for _, dir := range []string{stateRoot, reviewRoot} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			snapshot := filepath.Join(reviewRoot, "auth.json")
			var accessToken string
			if tc.expiresIn != 0 {
				accessToken = commandCodexJWT(time.Now().UTC().Add(tc.expiresIn))
				body, err := json.Marshal(map[string]any{
					"OPENAI_API_KEY": nil,
					"tokens": map[string]any{
						"id_token": "operator-id", "access_token": accessToken, "refresh_token": refreshToken,
					},
					"last_refresh": time.Now().UTC().Format(time.RFC3339Nano),
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(snapshot, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			settings := deputySettingsFixture(t)
			review := settings["review"].(map[string]any)
			review["input_root"], review["auth_snapshot"] = reviewRoot, snapshot
			if tc.claude {
				settings["agent_tree"].(map[string]any)["review_harness"] = "claude_code"
				review["auth_mode"] = "setup_token"
			}
			_, body := writeDeputySettings(t, settings, 0o600)
			if err := os.WriteFile(newDeputyPaths(stateRoot).Settings, body, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			err = runProbeLineupCommand(t.Context(), []string{
				"-root", root, "-review-credential-only", "-container-bin", "/nonexistent/container",
			}, &stdout, &stderr)
			printed := stdout.String() + stderr.String()
			if err != nil {
				printed += err.Error()
			}
			for _, secret := range []string{accessToken, refreshToken} {
				if secret != "" && strings.Contains(printed, secret) {
					t.Fatalf("output carries a token: %s", printed)
				}
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) ||
					!strings.Contains(err.Error(), "freesided renew-codex") {
					t.Fatalf("err = %v; want one naming %q and renew-codex", err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				var verdict reviewCredentialVerdict
				if err := json.Unmarshal(stdout.Bytes(), &verdict); err != nil {
					t.Fatalf("stdout %q: %v", stdout.String(), err)
				}
				if verdict.Checked != tc.wantChecked || verdict.LifetimeFloor != "1h0m0s" ||
					(verdict.ExpiresAt != nil) != tc.wantChecked {
					t.Fatalf("verdict = %+v", verdict)
				}
			}
			if _, err := os.Stat(filepath.Join(stateRoot, lineupProbeRecordName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the credential check wrote %s: %v", lineupProbeRecordName, err)
			}
		})
	}
}

func TestLineupProbeEnumsRegisterEveryMember(t *testing.T) {
	t.Parallel()
	for _, surface := range allLineupSurfaces {
		if !surface.valid() {
			t.Errorf("surface %q is registered but invalid", surface)
		}
	}
	for _, verdict := range allLineupVerdicts {
		if !verdict.valid() {
			t.Errorf("verdict %q is registered but invalid", verdict)
		}
	}
	if lineupSurface("").valid() || lineupVerdict("").valid() {
		t.Error("the zero value is valid")
	}
}
