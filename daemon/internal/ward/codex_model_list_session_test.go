package ward

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

const fakeCodexAppServer = `#!/bin/sh
[ -z "$FAKE_CRASH" ] || exit "$FAKE_CRASH"
while IFS= read -r line; do
	id="$(printf '%s' "$line" | jq -r '.id // empty')"
	method="$(printf '%s' "$line" | jq -r '.method')"
	case "$method" in
	initialize)
		printf '%s\n' '{"method":"remoteControl/status/changed","params":{}}'
		printf '{"id":%s,"result":{}}\n' "$id" ;;
	model/list)
		cursor="$(printf '%s' "$line" | jq -r '.params.cursor // empty')"
		if [ -z "$cursor" ]; then
			printf '{"id":%s,"result":{"data":[{"model":"gpt-a","displayName":"A","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}],"nextCursor":"$(x) '"'"'q"}}\n' "$id"
		else
			printf '{"id":%s,"method":"item/tool/requestUserInput","params":{}}\n' "$id"
			sleep 1
			printf '{"id":%s,"result":{"data":[{"model":"gpt-b","displayName":"B","supportedReasoningEfforts":[]}],"nextCursor":null}}\n' "$id"
		fi ;;
	esac
done
exit 0
`

func runCodexModelListSession(t *testing.T, env ...string) (LineupProbeOutput, string, time.Duration) {
	t.Helper()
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
	execfixture.Write(t, filepath.Join(bin, "codex"), []byte(fakeCodexAppServer), 0o700)
	script := strings.ReplaceAll(codexModelListSession(), lineupProbeRoot, root) +
		`printf '%s\n' "$status"`
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script) //nolint:gosec // the generated probe script under test
	cmd.Dir = root
	cmd.Env = append(os.Environ(), append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))...)
	started := time.Now()
	statusLine, err := cmd.Output()
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("session script: %v", err)
	}
	status, err := strconv.Atoi(strings.TrimSpace(string(statusLine)))
	if err != nil {
		t.Fatalf("status line %q", statusLine)
	}
	stdout, err := os.ReadFile(filepath.Join(root, "out", "stdout")) //nolint:gosec // test-owned temporary root
	if err != nil {
		t.Fatal(err)
	}
	return LineupProbeOutput{Version: []byte("codex-cli 0.162.1\n"), Stdout: stdout, ExitStatus: status},
		filepath.Join(root, "input"), elapsed
}

func TestCodexModelListSessionPagesTheAppServer(t *testing.T) {
	t.Parallel()
	out, input, _ := runCodexModelListSession(t)
	report, err := DecodeCodexModelReport(out, codexModelListCredential())
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []domain.DiscoveredModel{
		{ID: "gpt-a", DisplayName: "A", EffortLevels: []string{"low"}},
		{ID: "gpt-b", DisplayName: "B", EffortLevels: []string{}},
	}
	if !reflect.DeepEqual(report.Models, want) {
		t.Fatalf("models = %+v, want %+v", report.Models, want)
	}
	if _, err := os.Lstat(input); !os.IsNotExist(err) {
		t.Fatalf("the input pipe remains: %v", err)
	}
}

func TestCodexModelListSessionEndsWhenTheAppServerExits(t *testing.T) {
	t.Parallel()
	out, _, elapsed := runCodexModelListSession(t, "FAKE_CRASH=7")
	if out.ExitStatus != 7 {
		t.Fatalf("status = %d, want the app-server's 7", out.ExitStatus)
	}
	if elapsed > 30*time.Second {
		t.Fatalf("the script waited %v on an app-server that had exited", elapsed)
	}
	if _, err := DecodeCodexModelReport(out, codexModelListCredential()); err == nil {
		t.Fatal("decoded a session with no answers")
	}
}

func TestCodexModelListSessionAsksForThePickerListWithoutHiddenModels(t *testing.T) {
	t.Parallel()
	if strings.Contains(codexModelListSession(), "includeHidden") {
		t.Fatal("the model/list request sets includeHidden, so the picker would list hidden models")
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
