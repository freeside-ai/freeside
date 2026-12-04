package ward

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const (
	lineupProbeTestAgentImage  = "registry.example/agent@sha256:" + "1111111111111111111111111111111111111111111111111111111111111111"
	lineupProbeTestReviewImage = "registry.example/review@sha256:" + "2222222222222222222222222222222222222222222222222222222222222222"
)

func lineupProbeTestToken(t *testing.T) SetupToken {
	t.Helper()
	token, err := NewSetupToken([]byte(claudeEnrollmentTestToken))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func claudeWriterProbe(t *testing.T) LineupProbe {
	t.Helper()
	return LineupProbe{
		Harness: domain.HarnessClientClaudeCode, Image: lineupProbeTestAgentImage,
		Model: "claude-fable-5-1", NativeEffort: "high",
		Credential: SetupTokenProbeCredential(lineupProbeTestToken(t)),
	}
}

func claudeInitializeProbe(t *testing.T) LineupProbe {
	t.Helper()
	return LineupProbe{
		Harness: domain.HarnessClientClaudeCode, Image: lineupProbeTestAgentImage, Initialize: true,
		Credential: SetupTokenProbeCredential(lineupProbeTestToken(t)),
	}
}

func codexReviewerProbe() LineupProbe {
	return LineupProbe{
		Harness: domain.HarnessClientCodexCLI, Image: lineupProbeTestReviewImage,
		Model: "gpt-6.1-sol", NativeEffort: "xhigh",
		Credential: LineupProbeCredential{mode: CodexAuthSubscription, body: []byte(`{"tokens":{}}`)},
	}
}

func codexModelListProbe() LineupProbe {
	p := codexReviewerProbe()
	p.Model, p.NativeEffort, p.Initialize = "", "", true
	return p
}

// TestLineupProbeCommandGolden pins the probe programs: the flags each CLI
// launches with, the credential's removal before any output is written, the
// prompt as a positional argument, and the initialize probe's fixed request
// on stdin.
func TestLineupProbeCommandGolden(t *testing.T) {
	t.Parallel()
	claude := claudeWriterProbe(t)
	codex := codexReviewerProbe()
	commands := map[string][]string{
		"claude_code": lineupProbeCommand(claude, claudeReviewProvider{}.homeTarget(), claudeReviewProvider{}.configHomeTarget()),
		"claude_code_initialize": lineupProbeCommand(claudeInitializeProbe(t),
			claudeReviewProvider{}.homeTarget(), claudeReviewProvider{}.configHomeTarget()),
		"codex_cli": lineupProbeCommand(codex, codexReviewProvider{}.homeTarget(), codexReviewProvider{}.configHomeTarget()),
		"codex_cli_model_list": lineupProbeCommand(codexModelListProbe(),
			codexReviewProvider{}.homeTarget(), codexReviewProvider{}.configHomeTarget()),
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(commands); err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "lineup_probe_commands", body.Bytes())

	// A launch that sends no model or effort sends no option for it.
	claude.Model, claude.NativeEffort = "", ""
	script := lineupProbeCommand(claude, claudeReviewHome, claudeReviewConfigTarget)[2]
	if strings.Contains(script, "--model") || strings.Contains(script, "--effort") {
		t.Fatalf("empty launch values reached the command: %s", script)
	}
}

// The two refusals that motivated the probe (#1613), as each CLI printed
// them, are pinned here so a parser change that loses either fails.
const (
	claudeRefusedModelEnvelope = `{"type":"result","subtype":"success","is_error":true,"duration_ms":812,"num_turns":1,` +
		`"result":"API Error: 400 {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",` +
		`\"message\":\"claude-fable-5-1 is not available in this version of Claude Code: version 2.1.251 or newer is required\"}}",` +
		`"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0},"modelUsage":{}}`
	codexRefusedModelEvents = `{"type":"thread.started","thread_id":"t"}` + "\n" +
		`{"type":"turn.started"}` + "\n" +
		`{"type":"error","message":"{\"detail\":\"The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account.\"}"}` + "\n" +
		`{"type":"turn.failed","error":{"message":"{\"detail\":\"The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account.\"}"}}` + "\n"
)

func TestJudgeLineupProbe(t *testing.T) {
	t.Parallel()
	claudePass := `{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"OK",` +
		`"total_cost_usd":0.0213,"usage":{"input_tokens":9,"output_tokens":4},` +
		`"modelUsage":{"claude-fable-5-1[1m]":{"outputTokens":4}}}`
	codexPass := `{"type":"turn.started"}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":3100,"output_tokens":5}}`
	for _, tc := range []struct {
		name        string
		harness     domain.HarnessClientKind
		model       string
		out         LineupProbeOutput
		wantPass    bool
		wantRefusal string
	}{
		{
			name: "claude pass", harness: domain.HarnessClientClaudeCode, model: "claude-fable-5-1",
			out: LineupProbeOutput{Version: []byte("2.1.282 (Claude Code)\n"), Stdout: []byte(claudePass)}, wantPass: true,
		},
		{
			name: "claude refused model", harness: domain.HarnessClientClaudeCode, model: "claude-fable-5-1",
			out:         LineupProbeOutput{Version: []byte("2.1.220 (Claude Code)\n"), Stdout: []byte(claudeRefusedModelEnvelope), ExitStatus: 1},
			wantRefusal: "version 2.1.251 or newer is required",
		},
		{
			name: "claude refused effort", harness: domain.HarnessClientClaudeCode, model: "claude-fable-5-1",
			out: LineupProbeOutput{
				Stdout: []byte(`{"type":"result","is_error":true,"result":"API Error: 400 effort 'max' is not supported by this model"}`), ExitStatus: 1,
			},
			wantRefusal: "effort 'max' is not supported",
		},
		{
			name: "claude substituted model", harness: domain.HarnessClientClaudeCode, model: "claude-opus-5-5",
			out:         LineupProbeOutput{Stdout: []byte(claudePass)},
			wantRefusal: `answered with ["claude-fable-5-1[1m]"], not "claude-opus-5-5"`,
		},
		{
			name: "claude unstructured refusal on stderr", harness: domain.HarnessClientClaudeCode, model: "claude-fable-5-1",
			out:         LineupProbeOutput{Stderr: []byte("error: unknown option '--safe-mode'\n"), ExitStatus: 1},
			wantRefusal: "unknown option '--safe-mode'",
		},
		{
			name: "claude nonzero exit with a clean envelope", harness: domain.HarnessClientClaudeCode, model: "claude-fable-5-1",
			out:         LineupProbeOutput{Stdout: []byte(claudePass), ExitStatus: 2},
			wantRefusal: "exited 2",
		},
		{
			name: "codex pass", harness: domain.HarnessClientCodexCLI, model: "gpt-6.1-sol",
			out: LineupProbeOutput{Version: []byte("codex-cli 0.162.1\n"), Stdout: []byte(codexPass)}, wantPass: true,
		},
		{
			name: "codex refused model", harness: domain.HarnessClientCodexCLI, model: "gpt-6.1-sol",
			out:         LineupProbeOutput{Version: []byte("codex-cli 0.147.0\n"), Stdout: []byte(codexRefusedModelEvents), ExitStatus: 1},
			wantRefusal: "not supported when using Codex with a ChatGPT account",
		},
		{
			name: "codex error event without a terminal event", harness: domain.HarnessClientCodexCLI, model: "gpt-6.1-sol",
			out: LineupProbeOutput{
				Stdout: []byte(`{"type":"turn.started"}` + "\n" + `{"type":"error","message":"Unsupported value: 'xhigh' for reasoning.effort"}`), ExitStatus: 1,
			},
			wantRefusal: "Unsupported value: 'xhigh'",
		},
		{
			name: "codex completed then nonzero exit", harness: domain.HarnessClientCodexCLI, model: "gpt-6.1-sol",
			out:         LineupProbeOutput{Stdout: []byte(codexPass), Stderr: []byte("panic: late\n"), ExitStatus: 101},
			wantRefusal: "panic: late",
		},
		{
			name: "no output at all", harness: domain.HarnessClientCodexCLI, model: "gpt-6.1-sol",
			out: LineupProbeOutput{ExitStatus: 127}, wantRefusal: "exited 127 with no error message",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := JudgeLineupProbe(tc.harness, tc.model, tc.out)
			if got.Passed != tc.wantPass {
				t.Fatalf("passed = %v, want %v (refusal %q)", got.Passed, tc.wantPass, got.Refusal)
			}
			if tc.wantPass && got.Refusal != "" {
				t.Fatalf("a pass carries a refusal: %q", got.Refusal)
			}
			if !strings.Contains(got.Refusal, tc.wantRefusal) {
				t.Fatalf("refusal = %q, want it to contain %q", got.Refusal, tc.wantRefusal)
			}
			if got.CLIBuild != firstLine(tc.out.Version) {
				t.Fatalf("build = %q", got.CLIBuild)
			}
		})
	}
}

func TestJudgeLineupProbeReportsUsage(t *testing.T) {
	t.Parallel()
	got := JudgeLineupProbe(domain.HarnessClientClaudeCode, "m", LineupProbeOutput{Stdout: []byte(
		`{"type":"result","is_error":false,"total_cost_usd":0.0213,"usage":{"input_tokens":9,"output_tokens":4},"modelUsage":{"m":{}}}`,
	)})
	if !got.Passed || got.Usage.InputTokens == nil || *got.Usage.InputTokens != 9 ||
		got.Usage.OutputTokens == nil || *got.Usage.OutputTokens != 4 || got.Usage.CostUSD == nil || *got.Usage.CostUSD != "0.0213" {
		t.Fatalf("claude usage = %+v", got)
	}
	got = JudgeLineupProbe(domain.HarnessClientCodexCLI, "m", LineupProbeOutput{Stdout: []byte(
		`{"type":"turn.completed","usage":{"input_tokens":3100,"output_tokens":5}}`,
	)})
	if !got.Passed || *got.Usage.InputTokens != 3100 || *got.Usage.OutputTokens != 5 || got.Usage.CostUSD != nil {
		t.Fatalf("codex usage = %+v", got)
	}
}

func TestJudgeLineupProbeBoundsRefusalText(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", lineupProbeRefusalCap)
	got := JudgeLineupProbe(domain.HarnessClientCodexCLI, "m", LineupProbeOutput{Stderr: []byte(long), ExitStatus: 1})
	if len(got.Refusal) > lineupProbeRefusalCap || !strings.HasPrefix(got.Refusal, "é") || strings.ContainsRune(got.Refusal, '�') {
		t.Fatalf("refusal is %d bytes: %q...", len(got.Refusal), got.Refusal[:8])
	}
}

// lineupProbeFakeRuntime is the fake runtime with the probe container's
// export replaced by the files its command would have written. Every other
// container exports as the fake runtime does. exportFailure, when set, is
// what the probe container's export returns instead; it runs outside the
// fake's lock, so it may block until its context ends.
type lineupProbeFakeRuntime struct {
	*fakeRuntime
	files         []tarFile
	exportFailure func(context.Context) error
}

func (r *lineupProbeFakeRuntime) ExportRootFS(ctx context.Context, id string, dest io.Writer, limit int64) error {
	if !strings.HasPrefix(id, "freeside-lineup-probe-") {
		return r.fakeRuntime.ExportRootFS(ctx, id, dest, limit)
	}
	if r.exportFailure != nil {
		r.mu.Lock()
		r.record("export %s", id)
		r.mu.Unlock()
		return r.exportFailure(ctx)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record("export %s", id)
	if err := r.checkCtx(ctx); err != nil {
		return err
	}
	if c, ok := r.ctrs[id]; !ok || r.state(c, id) != StateStopped {
		return errors.New("export of a container that is not stopped")
	}
	return writeFilesTar(dest, r.files...)
}

func newLineupProbeFakeRuntime(t *testing.T, files ...tarFile) *lineupProbeFakeRuntime {
	t.Helper()
	return &lineupProbeFakeRuntime{fakeRuntime: newFakeRuntime(t), files: files}
}

func lineupProbeOutputFiles(version, stdout, stderr, status string) []tarFile {
	return []tarFile{
		{lineupProbeVersion, []byte(version)},
		{lineupProbeStdout, []byte(stdout)},
		{lineupProbeStderr, []byte(stderr)},
		{lineupProbeStatus, []byte(status)},
		{"/var/lib/freeside/lineup-probe/ready/ready", []byte("ready\n")},
	}
}

// probeLineupImageNoWait is ProbeLineupImage with a Sleep that returns at
// once. The fake runtime reports a container stopped after a set number of
// inspects, not after wall time, so the stop poll needs no real wait.
func probeLineupImageNoWait(
	ctx context.Context, rt Runtime, p LineupProbe, authorize RuntimeResourceAuthorizer,
) (LineupProbeOutput, error) {
	return probeLineupImage(ctx, rt, p, authorize, Config{Sleep: noWaitSleep})
}

// noWaitSleep is a Config.Sleep that waits for nothing.
func noWaitSleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func TestProbeLineupImageRunsOneContainedCallAndRemovesEverything(t *testing.T) {
	t.Parallel()
	for _, p := range []LineupProbe{claudeWriterProbe(t), codexReviewerProbe()} {
		t.Run(string(p.Harness), func(t *testing.T) {
			rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("2.1.282 (Claude Code)\n", `{"type":"result"}`, "warn\n", "1\n")...)
			var copied []string
			var credential []byte
			rt.onCopyIntoContainer = func(_, hostDir, targetDir string) error {
				copied = append(copied, targetDir)
				if targetDir == lineupProbeStageDir {
					body, err := os.ReadFile(filepath.Join(hostDir, lineupProbeCredName)) //nolint:gosec // G304: the stage directory the probe under test hands the fake runtime
					if err != nil {
						return err
					}
					credential = body
				}
				return nil
			}
			var spec ContainerSpec
			rt.onCreateContainer = func(s ContainerSpec) error { spec = s; return nil }
			var granted RuntimeResourceNames
			authorize := func(_ context.Context, names RuntimeResourceNames) error { granted = names; return nil }

			out, err := probeLineupImageNoWait(t.Context(), rt, p, authorize)
			if err != nil {
				t.Fatal(err)
			}
			if want := (LineupProbeOutput{
				Version: []byte("2.1.282 (Claude Code)\n"), Stdout: []byte(`{"type":"result"}`), Stderr: []byte("warn\n"), ExitStatus: 1,
			}); !bytes.Equal(out.Version, want.Version) || !bytes.Equal(out.Stdout, want.Stdout) ||
				!bytes.Equal(out.Stderr, want.Stderr) || out.ExitStatus != want.ExitStatus ||
				out.ProviderReached {
				t.Fatalf("output = %+v", out)
			}
			if !slices.Equal(copied, []string{lineupProbeStageDir, lineupProbeReadyDir}) {
				t.Fatalf("copies = %v, want the credential then the ready sentinel", copied)
			}
			if !bytes.Equal(credential, p.Credential.body) {
				t.Fatal("the container received a different credential")
			}
			if len(granted.Containers) != 1 || granted.Containers[0] != spec.Name ||
				!slices.Equal(granted.Networks, []string{spec.Network}) {
				t.Fatalf("authorized %+v for container %q on %q", granted, spec.Name, spec.Network)
			}
			if spec.Image != p.Image || len(spec.Mounts) != 0 || spec.NetworkDisabled ||
				!strings.HasPrefix(spec.Name, "freeside-lineup-probe-") || spec.Network != spec.Name+"-egress" {
				t.Fatalf("spec = %+v", spec)
			}
			for _, env := range spec.Env {
				if strings.Contains(env, string(p.Credential.body)) {
					t.Fatal("the credential reached the container environment")
				}
			}
			if !slices.Contains(spec.Env, "NO_PROXY=") || !slices.ContainsFunc(spec.Env, func(e string) bool {
				return strings.HasPrefix(e, "HTTPS_PROXY=http://127.0.0.1:")
			}) {
				t.Fatalf("the container is not routed through the proxy: %v", spec.Env)
			}
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if len(rt.ctrs) != 0 || len(rt.nets) != 0 {
				t.Fatalf("left %d containers and %d networks behind", len(rt.ctrs), len(rt.nets))
			}
		})
	}
}

// TestProbeLineupImageReportsWhetherTheProviderAnswered drives a client
// through the probe's proxy to a stand-in provider: ProviderReached is true
// once the provider sends a byte back, and false when the client only reached
// the proxy.
func TestProbeLineupImageReportsWhetherTheProviderAnswered(t *testing.T) {
	t.Parallel()
	provider := httptest.NewTLSServer(strayrequest.Ignore(http.NotFoundHandler()))
	t.Cleanup(provider.Close)
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp4", provider.Listener.Addr().String())
	}
	for name, tc := range map[string]struct {
		handshake bool
		want      bool
	}{
		"provider answered":       {handshake: true, want: true},
		"only connected to proxy": {handshake: false, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("v\n", "", "", "1\n")...)
			var spec ContainerSpec
			rt.onCreateContainer = func(s ContainerSpec) error { spec = s; return nil }
			var clientErr error
			rt.onCopyIntoContainer = func(_, _, targetDir string) error {
				if targetDir == lineupProbeReadyDir {
					clientErr = probeClientThroughProxy(spec.Env, tc.handshake)
				}
				return nil
			}
			out, err := probeLineupImage(t.Context(), rt, claudeWriterProbe(t), nil, Config{EgressDialContext: dial, Sleep: noWaitSleep})
			if err != nil || clientErr != nil {
				t.Fatalf("probe = %v, client = %v", err, clientErr)
			}
			if out.ProviderReached != tc.want {
				t.Fatalf("ProviderReached = %v, want %v", out.ProviderReached, tc.want)
			}
		})
	}
}

// probeClientThroughProxy does what the CLI does first: it opens a CONNECT
// tunnel to the Claude endpoint through the proxy env names and, with
// handshake, completes TLS through it, which takes bytes from the provider.
func probeClientThroughProxy(env []string, handshake bool) error {
	var proxyURL string
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "HTTPS_PROXY="); ok {
			proxyURL = v
		}
	}
	address, err := proxyAddress(proxyURL)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if !handshake {
		return nil
	}
	if _, err := io.WriteString(conn, "CONNECT api.anthropic.com:443 HTTP/1.1\r\nHost: api.anthropic.com:443\r\n\r\n"); err != nil {
		return err
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return fmt.Errorf("read CONNECT response: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("CONNECT status = %d", response.StatusCode)
	}
	//nolint:gosec // G402: the stand-in provider's certificate is self-signed
	client := tls.Client(conn, &tls.Config{ServerName: "api.anthropic.com", InsecureSkipVerify: true})
	return client.Handshake()
}

// The probe's names must pass the production rig manifest's namespace check,
// or every probe under a held lease fails before it creates anything.
func TestProbeLineupImageNamesBindUnderAHeldRigLease(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	state := filepath.Join(root, "state")
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "rig-host", PID: os.Getpid(), Note: "acceptance"},
		StateRoot: state, DatabasePath: filepath.Join(state, "freeside.db"),
		ListenAddress: "127.0.0.1:8677", SeedRoot: filepath.Join(root, "seed"),
		LeaseRoot: filepath.Join(root, "rig-locks"),
		Now:       func() time.Time { return time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })

	rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("2.1.282 (Claude Code)\n", `{"type":"result"}`, "", "0\n")...)
	var spec ContainerSpec
	rt.onCreateContainer = func(s ContainerSpec) error { spec = s; return nil }
	var manifest daemonlock.RigManifest
	authorize := func(_ context.Context, names RuntimeResourceNames) error {
		bound, err := daemonlock.BindRigRuntimeResources(state, lease.Token(), names.Containers, names.Volumes, names.Networks)
		manifest = bound
		return err
	}

	out, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), authorize)
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Stdout) != `{"type":"result"}` || out.ExitStatus != 0 {
		t.Fatalf("output = %+v", out)
	}
	if !slices.Equal(manifest.Resources.Containers, []string{spec.Name}) ||
		!slices.Equal(manifest.Resources.Networks, []string{spec.Network}) ||
		len(manifest.Resources.Volumes) != 0 {
		t.Fatalf("bound %+v for container %q on %q", manifest.Resources, spec.Name, spec.Network)
	}
}

func TestProbeLineupImageRefusesAnExportStillHoldingTheCredential(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]tarFile{
		"staged credential": {lineupProbeStageDir + "/" + lineupProbeCredName, []byte("token")},
		"codex auth":        {CodexAuthFileTarget, []byte(`{"tokens":{}}`)},
	} {
		t.Run(name, func(t *testing.T) {
			files := append(lineupProbeOutputFiles("v\n", "", "", "0\n"), held)
			rt := newLineupProbeFakeRuntime(t, files...)
			_, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil)
			if err == nil || !strings.Contains(err.Error(), "still holds the credential") {
				t.Fatalf("err = %v", err)
			}
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if len(rt.ctrs) != 0 || len(rt.nets) != 0 {
				t.Fatalf("left %d containers and %d networks behind", len(rt.ctrs), len(rt.nets))
			}
		})
	}
}

// TestLineupProbeCollectNamesAnExportThatRanOutOfBudget runs collect in a
// synctest bubble against an export that never finishes, so the export
// budget runs out in bubble time. The error names the stall and still
// carries the teardown check's failure.
func TestLineupProbeCollectNamesAnExportThatRanOutOfBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rt := newLineupProbeSequenceRuntime(t)
		rt.exportFailure = func(ctx context.Context) error {
			<-ctx.Done()
			return errors.New("container export: signal: killed")
		}
		run := newLineupProbeSequenceRun(t, rt)
		start := time.Now()
		_, err := run.collect(t.Context(), lineupProbeOutputCap)
		if !strings.Contains(fmt.Sprint(err), lineupProbeExportStalled) {
			t.Fatalf("collect = %v, want the stall named", err)
		}
		var cf *ConformanceFailure
		if !errors.As(err, &cf) || cf.Check != CheckTeardown {
			t.Fatalf("collect = %v, want the teardown check's failure inside", err)
		}
		if waited := time.Since(start); waited != lineupProbeExportTimeout {
			t.Fatalf("the export ran %v, want its %v budget", waited, lineupProbeExportTimeout)
		}
		if budget := fmt.Sprintf("its %d-minute budget", lineupProbeExportTimeout/time.Minute); !strings.Contains(lineupProbeExportStalled, budget) {
			t.Fatalf("lineupProbeExportStalled = %q, want it to name %q", lineupProbeExportStalled, budget)
		}
	})
}

// TestProbeLineupImageRemovesEverythingAfterAFailedExport fails the probe
// container's export at once. Teardown removes the container and the
// network. When teardown can't prove the container gone, the error names
// both objects and teardown leaves the network for the operator rather than
// fail on it.
func TestProbeLineupImageRemovesEverythingAfterAFailedExport(t *testing.T) {
	t.Parallel()
	failedExport := func(context.Context) error { return errors.New("container export: exit status 1") }
	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		rt := newLineupProbeSequenceRuntime(t)
		rt.exportFailure = failedExport
		_, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil)
		if err == nil || !strings.Contains(err.Error(), "export stopped container rootfs") {
			t.Fatalf("ProbeLineupImage = %v, want the export failure", err)
		}
		if strings.Contains(err.Error(), lineupProbeExportStalled) {
			t.Fatalf("ProbeLineupImage = %v, names a stall for an export that failed inside its budget", err)
		}
		if left := rt.leftovers(); left != "reaped" {
			t.Fatalf("runtime after the probe: %s, want nothing left", left)
		}
	})
	t.Run("removed on a retry", func(t *testing.T) {
		t.Parallel()
		rt := newLineupProbeSequenceRuntime(t)
		// The first inspect after the export is teardown's, and times out
		// as a stalled runtime's does; the retry's goes through.
		exported, failed := false, false
		rt.exportFailure = func(ctx context.Context) error {
			rt.mu.Lock()
			exported = true
			rt.mu.Unlock()
			return failedExport(ctx)
		}
		rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
			if exported && !failed && strings.HasPrefix(id, lineupProbeContainerPrefix) {
				failed = true
				return InspectReport{}, errors.New("container inspect: XPC timeout")
			}
			return rep, nil
		}
		if _, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil); err == nil ||
			strings.Contains(err.Error(), "behind") {
			t.Fatalf("ProbeLineupImage = %v, want only the export failure", err)
		}
		if left := rt.leftovers(); !failed || left != "reaped" {
			t.Fatalf("runtime after the probe: %s (inspect failed: %t), want nothing left", left, failed)
		}
	})
	t.Run("removed despite a failed listing", func(t *testing.T) {
		t.Parallel()
		rt := newLineupProbeSequenceRuntime(t)
		rt.exportFailure = failedExport
		// The first listing after the delete fails; the retry's inspect then
		// fails on the deleted container, and its listing proves it gone.
		deleted, failed := false, false
		rt.onDeleteContainer = func(id string) (bool, error) {
			if strings.HasPrefix(id, lineupProbeContainerPrefix) {
				deleted = true
			}
			return false, nil
		}
		rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
			if deleted && !failed {
				failed = true
				return nil, errors.New("container ls: XPC timeout")
			}
			return list, nil
		}
		_, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil)
		if err == nil || strings.Contains(err.Error(), "remove lineup probe container") ||
			strings.Contains(err.Error(), "behind") {
			t.Fatalf("ProbeLineupImage = %v, want only the export failure", err)
		}
		if left := rt.leftovers(); !failed || left != "reaped" {
			t.Fatalf("runtime after the probe: %s (listing failed: %t), want nothing left", left, failed)
		}
	})
	// Each case leaves teardown unable to prove the container gone: the
	// runtime keeps it, whatever its delete reports, or deletes it and then
	// can't list containers.
	for _, tc := range []struct {
		name        string
		keep        bool
		deleteErr   error
		listFailure bool
	}{
		{name: "delete fails", keep: true, deleteErr: errors.New("container delete: exit status 1")},
		{name: "delete reports success", keep: true},
		{name: "listing fails", listFailure: true},
	} {
		t.Run("unproven, "+tc.name, func(t *testing.T) {
			t.Parallel()
			rt := newLineupProbeSequenceRuntime(t)
			rt.exportFailure = failedExport
			var container string
			rt.onDeleteContainer = func(id string) (bool, error) {
				if strings.HasPrefix(id, lineupProbeContainerPrefix) {
					container = id
					return tc.keep, tc.deleteErr
				}
				return false, nil
			}
			if tc.listFailure {
				rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
					if container != "" {
						return nil, errors.New("container ls: signal: killed")
					}
					return list, nil
				}
			}
			_, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil)
			network := container + "-egress"
			for _, want := range []string{
				"left container " + container + " and network " + network + " behind",
				"was not checked for it",
				"`container delete --force " + container + "`",
				"`container network delete " + network + "`",
			} {
				if container == "" || !strings.Contains(fmt.Sprint(err), want) {
					t.Fatalf("ProbeLineupImage = %v, want it to say %q", err, want)
				}
			}
			rt.mu.Lock()
			defer rt.mu.Unlock()
			deletes := 0
			for _, call := range rt.calls {
				if strings.HasPrefix(call, "delete-network ") {
					t.Fatalf("teardown deleted the network a kept container still uses: %q", call)
				}
				if call == "delete-container "+container {
					deletes++
				}
			}
			// A kept container is deleted on every attempt; a deleted one,
			// once, since each retry's inspect finds it gone.
			if want := map[bool]int{true: lineupProbeReapAttempts, false: 1}[tc.keep]; deletes != want {
				t.Fatalf("teardown deleted the container %d times, want %d", deletes, want)
			}
		})
	}
}

func TestProbeLineupImageRefusesAnExportWithoutAStatus(t *testing.T) {
	t.Parallel()
	rt := newLineupProbeFakeRuntime(t, tarFile{lineupProbeStdout, []byte("x")})
	if _, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil); err == nil ||
		!strings.Contains(err.Error(), "no exit status") {
		t.Fatalf("err = %v", err)
	}
}

func TestProbeLineupImageRefusesBeforeCreatingAnything(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*LineupProbe){
		"tag-only image":      func(p *LineupProbe) { p.Image = "registry.example/agent:latest" },
		"option-shaped model": func(p *LineupProbe) { p.Model = "--dangerously-skip-permissions" },
		"spaced effort":       func(p *LineupProbe) { p.NativeEffort = "high --x" },
		"codex credential":    func(p *LineupProbe) { p.Credential = codexReviewerProbe().Credential },
		"no credential":       func(p *LineupProbe) { p.Credential = LineupProbeCredential{} },
		"CLI-held home": func(p *LineupProbe) {
			home := testCLIHeldHome
			p.Credential = LineupProbeCredential{mode: CodexAuthCLIHeld, home: &home}
		},
		"unknown harness":         func(p *LineupProbe) { p.Harness = "gemini_cli" },
		"codex without a model":   func(p *LineupProbe) { *p = codexReviewerProbe(); p.Model = "" },
		"initialize with a model": func(p *LineupProbe) { p.Initialize = true; p.NativeEffort = "" },
		"initialize with an effort": func(p *LineupProbe) {
			*p = claudeInitializeProbe(t)
			p.NativeEffort = "high"
		},
		"codex initialize with a model": func(p *LineupProbe) { *p = codexModelListProbe(); p.Model = "gpt-6.1-sol" },
	} {
		t.Run(name, func(t *testing.T) {
			p := claudeWriterProbe(t)
			change(&p)
			rt := newLineupProbeFakeRuntime(t)
			authorized := false
			if _, err := ProbeLineupImage(t.Context(), rt, p, func(context.Context, RuntimeResourceNames) error {
				authorized = true
				return nil
			}); err == nil {
				t.Fatal("probe accepted an invalid launch")
			}
			if authorized || len(rt.calls) != 0 {
				t.Fatalf("refusal reached the runtime: authorized=%v calls=%v", authorized, rt.calls)
			}
		})
	}
}

// TestProbeLineupImageRefusesAnUnattestedNetwork pins the probe's network
// attestation: a network whose inspected name or mode is wrong is refused
// before the proxy starts, so no container runs and no credential is copied.
func TestProbeLineupImageRefusesAnUnattestedNetwork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		change     func(*NetworkReport)
	}{
		{
			name: "NAT mode", want: "lineup probe network is not host-only",
			change: func(r *NetworkReport) { r.Mode = NetworkNAT },
		},
		{
			name: "wrong name", want: "lineup probe network inspection identified the wrong network",
			change: func(r *NetworkReport) { r.Name = lineupProbeNetworkName("000000000000") },
		},
	} {
		for _, p := range []LineupProbe{claudeWriterProbe(t), codexReviewerProbe()} {
			t.Run(tc.name+"/"+string(p.Harness), func(t *testing.T) {
				t.Parallel()
				rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("2.1.282 (Claude Code)\n", `{"type":"result"}`, "", "0\n")...)
				rt.onInspectNetwork = func(_ string, report NetworkReport) (NetworkReport, error) {
					tc.change(&report)
					// startConnectProxy refuses a blank gateway, so a proxy
					// started before the attestation would fail with "start
					// lineup probe proxy" instead of the refusal below.
					report.IPv4Gateway = ""
					return report, nil
				}
				rt.onCopyIntoContainer = func(string, string, string) error {
					t.Error("the probe copied into a container on an unattested network")
					return nil
				}
				if _, err := ProbeLineupImage(t.Context(), rt, p, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
				rt.mu.Lock()
				defer rt.mu.Unlock()
				for _, call := range rt.calls {
					if strings.HasPrefix(call, "create-container ") || strings.HasPrefix(call, "start-container ") ||
						strings.HasPrefix(call, "copy ") {
						t.Fatalf("the probe reached %q on an unattested network: %v", call, rt.calls)
					}
				}
				if len(rt.ctrs) != 0 || len(rt.nets) != 0 {
					t.Fatalf("left %d containers and %d networks behind", len(rt.ctrs), len(rt.nets))
				}
			})
		}
	}
}

func TestReviewSnapshotProbeCredential(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // fixture is a private directory
		t.Fatal(err)
	}
	write := func(name string, body []byte) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	fresh := write("fresh.json", codexHostAuthBody(t, "refresh-secret", now.Add(time.Hour), now))
	cred, err := ReviewSnapshotProbeCredential(domain.HarnessClientCodexCLI, CodexAuthSubscription, root, fresh, now)
	if err != nil {
		t.Fatal(err)
	}
	if cred.mode != CodexAuthSubscription || bytes.Contains(cred.body, []byte("refresh-secret")) {
		t.Fatal("the probe credential carries the refresh token")
	}

	stale := write("stale.json", codexHostAuthBody(t, "refresh-secret", now.Add(5*time.Minute), now))
	if _, err := ReviewSnapshotProbeCredential(domain.HarnessClientCodexCLI, CodexAuthSubscription, root, stale, now); err == nil ||
		!strings.Contains(err.Error(), "renew-codex") {
		t.Fatalf("near-expiry token: err = %v", err)
	}

	token := write("token", []byte(claudeEnrollmentTestToken+"\n"))
	cred, err = ReviewSnapshotProbeCredential(domain.HarnessClientClaudeCode, CodexAuthSetupToken, root, token, now)
	if err != nil || string(cred.body) != claudeEnrollmentTestToken {
		t.Fatalf("claude snapshot: %q, %v", cred.body, err)
	}
	if _, err := ReviewSnapshotProbeCredential(domain.HarnessClientClaudeCode, CodexAuthSubscription, root, token, now); err == nil {
		t.Fatal("a Claude reviewer accepted a Codex auth mode")
	}
	if _, err := ReviewSnapshotProbeCredential(domain.HarnessClientClaudeCode, CodexAuthCLIHeld, root, token, now); err == nil ||
		!strings.Contains(err.Error(), "CLIHeldHomeProbeCredential") {
		t.Fatalf("a CLI-held mode read as a snapshot: %v", err)
	}
}

// TestRecoverLineupProbeNetworks pins the rig-recovery reap of a killed
// probe's network: it deletes a recorded probe network only when the
// network's labels bind it to the slice its name carries, refuses otherwise
// without deleting anything, and leaves every other recorded name alone.
func TestRecoverLineupProbeNetworks(t *testing.T) {
	t.Parallel()
	const slice = "0123456789ab"
	probe := lineupProbeNetworkName(slice)
	other := lineupProbeNetworkName("ba9876543210")
	review := "freeside-review-review-" + strings.Repeat("a", 24) + "-egress"
	owner := Label{Key: ownershipLabelKey, Value: slice + strings.Repeat("c", 20)}
	probeLabels := append(runLabels("lineup-probe-"+slice), owner)
	for name, tc := range map[string]struct {
		labels       []Label
		hideLabels   bool
		wantRefusal  bool
		wantDeletion bool
	}{
		"labeled probe network": {labels: probeLabels, wantDeletion: true},
		"labels unobserved":     {labels: probeLabels, hideLabels: true, wantRefusal: true},
		"run label missing":     {labels: []Label{owner}, wantRefusal: true},
		"run label for another slice": {
			labels: append(runLabels("lineup-probe-ba9876543210"), owner), wantRefusal: true,
		},
		"ownership label missing": {labels: runLabels("lineup-probe-" + slice), wantRefusal: true},
		"ownership label for another slice": {
			labels:      append(runLabels("lineup-probe-"+slice), Label{Key: ownershipLabelKey, Value: strings.Repeat("d", 32)}),
			wantRefusal: true,
		},
		"two ownership labels": {
			labels:      append(slices.Clone(probeLabels), Label{Key: ownershipLabelKey, Value: slice + strings.Repeat("e", 20)}),
			wantRefusal: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rt := newFakeRuntime(t)
			rt.nets[probe] = &fakeNetwork{labels: tc.labels, created: "2026-11-25T00:00:00Z"}
			rt.nets[review] = &fakeNetwork{labels: runLabels("review"), created: "2026-11-25T00:00:00Z"}
			if tc.hideLabels {
				rt.onListNetworks = func(out []NetworkSummary) ([]NetworkSummary, error) {
					for i := range out {
						out[i].Labels, out[i].LabelsObserved = nil, false
					}
					return out, nil
				}
			}
			// other is recorded but absent: nothing to do for it.
			err := RecoverLineupProbeNetworks(t.Context(), rt, []string{review, probe, other})
			if tc.wantRefusal {
				if err == nil || !strings.Contains(err.Error(), probe) {
					t.Fatalf("recover error = %v, want a refusal naming %q", err, probe)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			_, present := rt.nets[probe]
			if present == tc.wantDeletion {
				t.Fatalf("probe network present after recovery = %v, want %v", present, !tc.wantDeletion)
			}
			if _, ok := rt.nets[review]; !ok {
				t.Fatal("recovery deleted a recorded network outside the lineup probe shape")
			}
			for _, call := range rt.calls {
				if strings.HasPrefix(call, "delete-network ") && call != "delete-network "+probe {
					t.Fatalf("recovery ran %q", call)
				}
			}
		})
	}
}

func TestRecoverLineupProbeNetworksIgnoresOtherNames(t *testing.T) {
	t.Parallel()
	rt := newFakeRuntime(t)
	review := "freeside-review-review-" + strings.Repeat("a", 24) + "-egress"
	if err := RecoverLineupProbeNetworks(t.Context(), rt, []string{review}); err != nil {
		t.Fatal(err)
	}
	if len(rt.calls) != 0 {
		t.Fatalf("recovery with no probe network touched the runtime: %v", rt.calls)
	}
}
