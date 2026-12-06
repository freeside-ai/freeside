package ward

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

func lineupProbeClaimsArchive(t *testing.T, entries ...tar.Header) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, hdr := range entries {
		body := []byte(hdr.Linkname)
		if hdr.Typeflag == tar.TypeReg {
			body = []byte(hdr.Uname)
			hdr.Size = int64(len(body))
		}
		hdr.Uname = ""
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeFifo {
			body = nil
		}
		hdr.Mode = 0o644
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func lineupProbeClaimsFile(name, body string) tar.Header {
	return tar.Header{Name: strings.TrimPrefix(name, "/"), Typeflag: tar.TypeReg, Uname: body}
}

func lineupProbeClaimsProxyAddress(t *testing.T, env []string) string {
	t.Helper()
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "HTTPS_PROXY="); ok {
			address, err := proxyAddress(v)
			if err != nil {
				t.Fatal(err)
			}
			return address
		}
	}
	t.Fatalf("no HTTPS_PROXY in %v", env)
	return ""
}

func lineupProbeClaimsConnect(address, target string) (int, error) {
	conn, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		return 0, err
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, err
	}
	_ = response.Body.Close()
	return response.StatusCode, nil
}

func TestLineupProbeRemovesItsHostStagingAndExportDirectoriesBeforeReturning(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("v\n", `{"type":"result"}`, "", "0\n")...)
	staged := false
	rt.onCopyIntoContainer = func(_, hostDir, _ string) error {
		if strings.HasPrefix(hostDir, tmp) {
			staged = true
		}
		return nil
	}
	if _, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil); err != nil {
		t.Fatal(err)
	}
	if !staged {
		t.Fatal("the probe staged its credential outside the temporary directory under test")
	}
	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("the probe left %d host directories behind, the first %q", len(left), left[0].Name())
	}
}

func TestLineupProbeCopyTargetsSitAtTheRootBecauseTheHostCopiesBeforeTheScriptCreatesAnything(t *testing.T) {
	t.Parallel()
	for _, target := range []string{lineupProbeStageDir, lineupProbeReadyDir} {
		if path.Dir(target) != "/" {
			t.Errorf("copy target %q has a parent the container's script must create first", target)
		}
	}
}

func TestLineupProbeGivesAnInitializeAnswerRoomBeyondThePromptCap(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", lineupProbeOutputCap+1)
	rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("v\n", big, "", "0\n")...)
	out, err := probeLineupImageNoWait(t.Context(), rt, claudeInitializeProbe(t), nil)
	if err != nil {
		t.Fatalf("initialize probe with a %d-byte answer = %v, want it read", len(big), err)
	}
	if len(out.Stdout) != len(big) {
		t.Fatalf("stdout = %d bytes, want %d", len(out.Stdout), len(big))
	}
}

func TestLineupProbeRunEndsAtItsTimeoutWhenTheContainerNeverStops(t *testing.T) {
	t.Parallel()
	rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("v\n", "", "", "0\n")...)
	var mu sync.Mutex
	started, stopped := false, false
	var waited time.Duration
	rt.onStart = func(id string) error {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(id, lineupProbeContainerPrefix) {
			started = true
		}
		return nil
	}
	rt.onStop = func(id string) error {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(id, lineupProbeContainerPrefix) {
			stopped = true
		}
		return nil
	}
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(id, lineupProbeContainerPrefix) && started && !stopped {
			rep.State = StateRunning
		}
		return rep, nil
	}
	sleep := func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		if started && !stopped {
			waited += d
		}
		return ctx.Err()
	}
	if _, err := probeLineupImage(t.Context(), rt, claudeWriterProbe(t), nil, Config{Sleep: sleep}); err == nil {
		t.Fatal("a probe whose container never stopped succeeded")
	}
	mu.Lock()
	defer mu.Unlock()
	if !stopped {
		t.Fatal("the host never stopped the container")
	}
	if waited < lineupProbeTimeout-time.Minute || waited > lineupProbeTimeout {
		t.Fatalf("the host waited %v for the container, want its %v budget", waited, lineupProbeTimeout)
	}
}

func TestLineupProbeScriptWaitsFitInsideTheHostTimeoutSoTheScriptRecordsTheStatus(t *testing.T) {
	t.Parallel()
	waits := time.Duration(lineupProbeReadyTicks+lineupProbeCodexAnswerTicks+lineupProbeCodexExitTicks) * time.Second
	if waits >= lineupProbeTimeout {
		t.Fatalf("the script's waits add to %v, not inside the host's %v timeout", waits, lineupProbeTimeout)
	}
}

func TestLineupProbeExportOutlivesTheCallersCancellation(t *testing.T) {
	t.Parallel()
	rt := newLineupProbeSequenceRuntime(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var exportErr error
	rt.exportFailure = func(exportCtx context.Context) error {
		cancel()
		exportErr = exportCtx.Err()
		return errors.New("container export: exit status 1")
	}
	run := newLineupProbeSequenceRun(t, rt)
	if _, err := run.collect(ctx, lineupProbeOutputCap); err == nil {
		t.Fatal("collect succeeded over a failed export")
	}
	if exportErr != nil {
		t.Fatalf("the export saw the caller's cancellation: %v", exportErr)
	}
}

func TestLineupProbeReapRetriesWaitTheirDelayApart(t *testing.T) {
	t.Parallel()
	rt := newLineupProbeSequenceRuntime(t)
	rt.exportFailure = func(context.Context) error { return errors.New("container export: exit status 1") }
	var events []string
	rt.onDeleteContainer = func(id string) (bool, error) {
		if strings.HasPrefix(id, lineupProbeContainerPrefix) {
			events = append(events, "delete")
			return true, nil
		}
		return false, nil
	}
	sleep := func(ctx context.Context, d time.Duration) error {
		if len(events) > 0 {
			events = append(events, d.String())
		}
		return ctx.Err()
	}
	if _, err := probeLineupImage(t.Context(), rt, claudeWriterProbe(t), nil, Config{Sleep: sleep}); err == nil {
		t.Fatal("a probe whose container was kept succeeded")
	}
	delay := lineupProbeReapRetryDelay.String()
	want := []string{"delete", delay, "delete", delay, "delete"}
	if strings.Join(events, " ") != strings.Join(want, " ") {
		t.Fatalf("teardown = %v, want %v", events, want)
	}
}

func TestLineupProbeExportMayCarryTheInputPipeBecauseItSitsOutsideTheForbiddenPaths(t *testing.T) {
	t.Parallel()
	archive := lineupProbeClaimsArchive(t,
		lineupProbeClaimsFile(lineupProbeStdout, "{}"),
		lineupProbeClaimsFile(lineupProbeStatus, "0\n"),
		tar.Header{Name: strings.TrimPrefix(lineupProbeInput, "/"), Typeflag: tar.TypeFifo},
	)
	out, err := readLineupProbeArchive(archive, lineupProbeInitializeOutputCap)
	if err != nil {
		t.Fatalf("an export holding the input pipe = %v, want it read", err)
	}
	if string(out.Stdout) != "{}" {
		t.Fatalf("stdout = %q", out.Stdout)
	}
}

func TestLineupProbeArchiveRefusesWhatTheProbeCannotHaveWritten(t *testing.T) {
	t.Parallel()
	status := lineupProbeClaimsFile(lineupProbeStatus, "0\n")
	for name, entries := range map[string][]tar.Header{
		"duplicate stdout": {
			lineupProbeClaimsFile(lineupProbeStdout, "a"), lineupProbeClaimsFile(lineupProbeStdout, "b"), status,
		},
		"symlinked stdout": {
			{Name: strings.TrimPrefix(lineupProbeStdout, "/"), Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, status,
		},
		"status above 255":   {lineupProbeClaimsFile(lineupProbeStatus, "256\n")},
		"status not numeric": {lineupProbeClaimsFile(lineupProbeStatus, "ok\n")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readLineupProbeArchive(lineupProbeClaimsArchive(t, entries...), lineupProbeOutputCap); err == nil {
				t.Fatal("the archive was read")
			}
		})
	}
}

func TestLineupProbeArchiveReadsAMissingOutputAsEmpty(t *testing.T) {
	t.Parallel()
	out, err := readLineupProbeArchive(lineupProbeClaimsArchive(t, lineupProbeClaimsFile(lineupProbeStatus, "3\n")), lineupProbeOutputCap)
	if err != nil {
		t.Fatalf("an export with only a status = %v, want it read", err)
	}
	if len(out.Version) != 0 || len(out.Stdout) != 0 || len(out.Stderr) != 0 || out.ExitStatus != 3 {
		t.Fatalf("output = %+v, want empty outputs and status 3", out)
	}
}

func TestLineupProbeJudgmentIgnoresWhetherTheProviderWasReached(t *testing.T) {
	t.Parallel()
	for _, out := range []LineupProbeOutput{
		{Stdout: []byte(`{"type":"result","is_error":false,"modelUsage":{"m":{}}}`)},
		{Stderr: []byte("boom\n"), ExitStatus: 1},
	} {
		reached := out
		reached.ProviderReached = true
		if a, b := JudgeLineupProbe(domain.HarnessClientClaudeCode, "m", out),
			JudgeLineupProbe(domain.HarnessClientClaudeCode, "m", reached); a != (LineupProbeVerdict{
			Passed: b.Passed, Refusal: b.Refusal, CLIBuild: b.CLIBuild, Usage: a.Usage,
		}) {
			t.Fatalf("verdict without the provider = %+v, with it = %+v", a, b)
		}
	}
}

func TestLineupProbeRefusesAControlCharacterInAnOptionValue(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"claude\x00fable", "high\x7f"} {
		p := claudeWriterProbe(t)
		p.Model = value
		if err := p.validate(); err == nil {
			t.Errorf("model %q was accepted as one option value", value)
		}
	}
}

func TestLineupProbeRefusesAnAntigravityHarnessBeforeTheRuntime(t *testing.T) {
	t.Parallel()
	p := claudeWriterProbe(t)
	p.Harness = domain.HarnessClientAntigravityCLI
	rt := newLineupProbeFakeRuntime(t)
	if _, err := ProbeLineupImage(t.Context(), rt, p, nil); err == nil {
		t.Fatal("an Antigravity probe ran")
	}
	if len(rt.calls) != 0 {
		t.Fatalf("an Antigravity probe reached the runtime: %v", rt.calls)
	}
}

func TestLineupProbeProxyRefusesAHostOutsideTheCredentialsProvider(t *testing.T) {
	t.Parallel()
	dial := func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, server) }()
		return client, nil
	}
	rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("v\n", "", "", "0\n")...)
	var spec ContainerSpec
	rt.onCreateContainer = func(s ContainerSpec) error { spec = s; return nil }
	statuses := map[string]int{}
	var connectErr error
	rt.onCopyIntoContainer = func(_, _, targetDir string) error {
		if targetDir != lineupProbeReadyDir {
			return nil
		}
		address := lineupProbeClaimsProxyAddress(t, spec.Env)
		for _, target := range []string{"api.anthropic.com:443", "chatgpt.com:443"} {
			status, err := lineupProbeClaimsConnect(address, target)
			if err != nil {
				connectErr = err
			}
			statuses[target] = status
		}
		return nil
	}
	if _, err := probeLineupImage(t.Context(), rt, claudeWriterProbe(t), nil, Config{EgressDialContext: dial, Sleep: noWaitSleep}); err != nil {
		t.Fatal(err)
	}
	if connectErr != nil {
		t.Fatal(connectErr)
	}
	if statuses["api.anthropic.com:443"] != http.StatusOK || statuses["chatgpt.com:443"] == http.StatusOK {
		t.Fatalf("CONNECT statuses = %v, want only the Claude endpoint admitted", statuses)
	}
}

func TestLineupProbeNamesItsObjectsWithTheSliceItsOwnershipLabelStartsWith(t *testing.T) {
	t.Parallel()
	rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("v\n", "", "", "0\n")...)
	var spec ContainerSpec
	rt.onCreateContainer = func(s ContainerSpec) error { spec = s; return nil }
	if _, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil); err != nil {
		t.Fatal(err)
	}
	slice, ok := wardname.LineupProbeNetworkSlice(spec.Network)
	if !ok {
		t.Fatalf("network %q does not parse as a lineup probe network", spec.Network)
	}
	if spec.Name != lineupProbeContainerName(slice) {
		t.Fatalf("container %q, want the one named by slice %q", spec.Name, slice)
	}
	for _, label := range spec.Labels {
		if label.Key == ownershipLabelKey && !strings.HasPrefix(label.Value, slice) {
			t.Fatalf("ownership label %q does not start with the names' slice %q", label.Value, slice)
		}
	}
}

func TestLineupProbeTeardownClosesTheProxyBeforeDeletingTheNetwork(t *testing.T) {
	t.Parallel()
	rt := newLineupProbeFakeRuntime(t, lineupProbeOutputFiles("v\n", "", "", "0\n")...)
	var spec ContainerSpec
	rt.onCreateContainer = func(s ContainerSpec) error { spec = s; return nil }
	var reachable []string
	rt.onDeleteNetwork = func(name string) (bool, error) {
		conn, err := net.DialTimeout("tcp4", lineupProbeClaimsProxyAddress(t, spec.Env), time.Second)
		if err == nil {
			_ = conn.Close()
			reachable = append(reachable, name)
		}
		return false, nil
	}
	if _, err := probeLineupImageNoWait(t.Context(), rt, claudeWriterProbe(t), nil); err != nil {
		t.Fatal(err)
	}
	if spec.Network == "" || rt.callIndex("delete-network "+spec.Network) == -1 {
		t.Fatalf("teardown never deleted the network: %v", rt.calls)
	}
	if len(reachable) != 0 {
		t.Fatalf("the proxy still accepted connections while teardown deleted %v", reachable)
	}
}

func TestLineupProbeRefusalTruncatesOnARuneBoundary(t *testing.T) {
	t.Parallel()
	result := "a" + strings.Repeat("é", lineupProbeRefusalCap)
	envelope := `{"type":"result","is_error":true,"result":"` + result + `"}`
	got := JudgeLineupProbe(domain.HarnessClientClaudeCode, "m", LineupProbeOutput{Stdout: []byte(envelope), ExitStatus: 1})
	if len(got.Refusal) > lineupProbeRefusalCap || !utf8.ValidString(got.Refusal) ||
		strings.ContainsRune(got.Refusal, utf8.RuneError) || !strings.HasPrefix(got.Refusal, "aé") {
		t.Fatalf("refusal is %d bytes, valid %t", len(got.Refusal), utf8.ValidString(got.Refusal))
	}
}

func TestRecoverLineupProbeNetworksDeletesNothingWhenAnyPresentNetworkFailsItsCheck(t *testing.T) {
	t.Parallel()
	const good, bad = "0123456789ab", "ba9876543210"
	goodNetwork, badNetwork := lineupProbeNetworkName(good), lineupProbeNetworkName(bad)
	rt := newFakeRuntime(t)
	rt.nets[goodNetwork] = &fakeNetwork{
		labels:  append(runLabels("lineup-probe-"+good), Label{Key: ownershipLabelKey, Value: good + strings.Repeat("c", 20)}),
		created: "2026-11-25T00:00:00Z",
	}
	rt.nets[badNetwork] = &fakeNetwork{labels: runLabels("lineup-probe-" + bad), created: "2026-11-25T00:00:00Z"}
	err := RecoverLineupProbeNetworks(t.Context(), rt, []string{goodNetwork, badNetwork})
	if err == nil || !strings.Contains(err.Error(), badNetwork) {
		t.Fatalf("recover = %v, want a refusal naming %q", err, badNetwork)
	}
	if _, ok := rt.nets[goodNetwork]; !ok {
		t.Fatal("recovery deleted a checked network although another one failed its check")
	}
}

func TestRecoverLineupProbeNetworksRefusesAnOwnershipLabelThatIsNotAToken(t *testing.T) {
	t.Parallel()
	const slice = "0123456789ab"
	network := lineupProbeNetworkName(slice)
	rt := newFakeRuntime(t)
	rt.nets[network] = &fakeNetwork{
		labels:  append(runLabels("lineup-probe-"+slice), Label{Key: ownershipLabelKey, Value: slice + strings.Repeat("z", 20)}),
		created: "2026-11-25T00:00:00Z",
	}
	if err := RecoverLineupProbeNetworks(t.Context(), rt, []string{network}); err == nil {
		t.Fatal("recovery accepted an ownership label that newOwnershipLabel cannot have made")
	}
	if _, ok := rt.nets[network]; !ok {
		t.Fatal("recovery deleted a network whose ownership label is not a token")
	}
}

func TestOwnershipTokenFormatMatchesWhatNewOwnershipLabelMakes(t *testing.T) {
	t.Parallel()
	label, err := newOwnershipLabel()
	if err != nil {
		t.Fatal(err)
	}
	if !ownershipTokenFormat.MatchString(label.Value) {
		t.Fatalf("ownershipTokenFormat refuses the fresh token %q", label.Value)
	}
}

const lineupProbeClaimsEndlessAppServer = `#!/bin/sh
while IFS= read -r line; do
	id="$(printf '%s' "$line" | jq -r '.id // empty')"
	[ -n "$id" ] || continue
	printf '{"id":%s,"result":{"data":[{"model":"gpt-%s","displayName":"G","supportedReasoningEfforts":[]}],"nextCursor":"more"}}\n' "$id" "$id"
done
exit 0
`

func TestCodexModelListSessionStopsAtThePageCapWhileTheServerStillHasACursor(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"jq", "mkfifo"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("the session script needs %s", tool)
		}
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{bin, filepath.Join(root, "out")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	execfixture.Write(t, filepath.Join(bin, "codex"), []byte(lineupProbeClaimsEndlessAppServer), 0o700)
	script := strings.ReplaceAll(codexModelListSession(), lineupProbeRoot, root)
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script) //nolint:gosec // the generated probe script under test
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("session script: %v: %s", err, out)
	}
	stdout, err := os.ReadFile(filepath.Join(root, "out", "stdout")) //nolint:gosec // test-owned temporary root
	if err != nil {
		t.Fatal(err)
	}
	last := lineupProbeCodexMaxPages + 1
	if !bytes.Contains(stdout, fmt.Appendf(nil, `"id":%d,`, last)) || bytes.Contains(stdout, fmt.Appendf(nil, `"id":%d,`, last+1)) {
		t.Fatalf("answers = %s, want pages up to id %d and none after", stdout, last)
	}
	report, err := DecodeCodexModelReport(LineupProbeOutput{Version: []byte("codex-cli 0.162.1\n"), Stdout: stdout}, codexModelListCredential())
	if !errors.Is(err, ErrModelReportIncomplete) {
		t.Fatalf("decode = %+v, %v, want the list refused as incomplete", report, err)
	}
}
