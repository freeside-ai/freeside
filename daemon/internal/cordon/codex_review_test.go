package cordon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func codexAccessSnapshot(t *testing.T) (runnerio.CodexAccessSnapshot, []byte) {
	t.Helper()
	payload := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(4*time.Hour).Unix()))
	body := fmt.Appendf(nil,
		`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":"h.%s.s","refresh_token":"","account_id":"acct-fixture"}}`,
		payload)
	snapshot, err := runnerio.NewCodexAccessSnapshot(body)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, body
}

func codexConfig(t *testing.T) Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.CodexCLI = filepath.Join(cfg.Home, "bin", "codex")
	if err := os.MkdirAll(filepath.Dir(cfg.CodexCLI), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.CodexCLI, []byte("the Codex CLI"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(cfg.CodexCLI)
	if err != nil {
		t.Fatal(err)
	}
	cfg.CodexCLISHA256 = digest
	return cfg
}

func codexReviewRequest(t *testing.T, id string) CodexReviewRequest {
	t.Helper()
	snapshot, _ := codexAccessSnapshot(t)
	return CodexReviewRequest{
		Class: domain.BackendCordonedHostProcess, RunID: id, Repository: "owner/repo", BaseRef: "main",
		HeadSHA: "0123456789abcdef0123456789abcdef01234567", Prompt: []byte("review the candidate"),
		Instructions: []byte("# Review instructions\n"), Args: codexFixtureArgs(),
		Credential: snapshot, Checkout: &fakeSeeder{}, Configuration: "sha256:review-configuration",
	}
}

func codexFixtureArgs() []string {
	return []string{
		"exec", "--json", "--ephemeral", "--skip-git-repo-check", "-s", "danger-full-access",
		"-m", "gpt-fixture", "--ignore-user-config", "--ignore-rules",
	}
}

func TestCodexReviewKeepsTheSnapshotOutOfTheRunAndRelaysItsToken(t *testing.T) {
	t.Parallel()
	cfg := codexConfig(t)
	const id = "run-codex-review"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		req := codexReviewRequest(t, id)
		var tokens struct {
			Tokens struct {
				AccessToken string `json:"access_token"`
			} `json:"tokens"`
		}
		if err := json.Unmarshal(req.Credential.Reveal(), &tokens); err != nil {
			t.Fatal(err)
		}
		var staged, stdin, catalog, rules []byte
		snapshotDuringRun := true
		launcher := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			if slices.Contains(spec.argv, probeVerb[len(probeVerb)-1]) {
				passingProbe(spec, p)
				return
			}
			staged, _ = os.ReadFile(filepath.Join(l.codexHome, "auth.json"))
			catalog, _ = os.ReadFile(l.codexCatalog)
			rules, _ = os.ReadFile(l.rules)
			snapshotDuringRun = exists(t, l.codexAuth)
			stdin, _ = io.ReadAll(spec.stdin)
			_, _ = io.WriteString(spec.stdout, "{\"type\":\"turn.completed\"}\n")
			p.exit(0)
		}}
		b := fakeBackend(t, cfg, launcher)
		got, err := b.CodexReview(t.Context(), req)
		if err != nil {
			t.Fatalf("CodexReview: %v", err)
		}
		if got.EndedBy != EndedByExited || got.ExitCode != 0 || got.Configuration != req.Configuration {
			t.Fatalf("CodexReview = %+v", got)
		}
		if recovered, err := b.RecoverReview(t.Context(), id); err != nil || recovered != got {
			t.Fatalf("RecoverReview = %+v, %v; want the run's own end and configuration %+v", recovered, err, got)
		}
		if snapshotDuringRun {
			t.Fatal("the staged snapshot was still on disk while the CLI ran")
		}
		if len(staged) == 0 || bytes.Contains(staged, []byte(tokens.Tokens.AccessToken)) || !bytes.Contains(staged, []byte(`"account_id":"acct-fixture"`)) {
			t.Fatalf("the CLI's sign-in is %s, want an inert one for the snapshot's account", staged)
		}
		if string(stdin) != "review the candidate" {
			t.Fatalf("stdin = %q, want the prompt", stdin)
		}
		if exists(t, l.codexAuth) {
			t.Fatal("the staged credential outlived the run")
		}
		agent := launcher.specs[len(launcher.specs)-1]
		if launcher.secrets[len(launcher.secrets)-1] != nil || agent.secret != nil {
			t.Fatal("a Codex review was handed a token pipe")
		}
		if agent.argv[len(agent.argv)-1] != "-" || !slices.Contains(agent.argv, cfg.CodexCLI) {
			t.Fatalf("argv = %q, want the pinned Codex CLI reading its prompt from stdin", agent.argv)
		}
		closure := slices.Index(agent.argv, "--disable")
		if closure < 0 || !slices.Contains(agent.argv[closure:], "view_image") ||
			!slices.Contains(agent.argv, "model_catalog_json="+strconv.Quote(l.codexCatalog)) {
			t.Fatalf("argv = %q, want the cordon's tool closure", agent.argv)
		}
		if !bytes.Contains(catalog, []byte(`"apply_patch_tool_type":null`)) || bytes.Contains(catalog, []byte("grep_files")) {
			t.Fatalf("the run's model list is %s, want the sealed one", catalog)
		}
		if !bytes.Contains(rules, []byte("(deny file-read* file-read-data file-read-xattr (literal "+sbString(l.codexAuth)+"))")) ||
			bytes.Contains(rules, []byte("process-path "+sbString(cfg.CodexCLI))) {
			t.Fatal("the run's rule file does not keep the snapshot from every process")
		}
		relay := slices.IndexFunc(agent.argv, func(a string) bool { return strings.HasPrefix(a, "model_providers."+codexRelayName+"=") })
		if relay < 0 || !strings.Contains(agent.argv[relay], `base_url="http://127.0.0.1:`) ||
			!slices.ContainsFunc(agent.env, func(e string) bool { return strings.HasPrefix(e, codexRefreshVariable+"=http://127.0.0.1:") }) {
			t.Fatalf("argv = %q, env = %q; want the CLI pointed at the run's relay", agent.argv, agent.env)
		}
		if !slices.Contains(agent.env, CodexHomeVariable+"="+l.codexHome) {
			t.Fatalf("env = %q, want CODEX_HOME at the run's own home", agent.env)
		}
		for _, part := range append(slices.Clone(agent.argv), agent.env...) {
			if strings.Contains(part, "access_token") || strings.HasPrefix(part, "CLAUDE_CODE_OAUTH_TOKEN") {
				t.Fatalf("the launch carries a credential in %q", part)
			}
		}
	})
}

func TestCodexReviewRecoveryRemovesTheCredentialALostRunLeft(t *testing.T) {
	t.Parallel()
	cfg := codexConfig(t)
	const id = "run-codex-lost"
	synctest.Test(t, func(t *testing.T) {
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		l, err := b.claimLaunch(id)
		if err != nil {
			t.Fatal(err)
		}
		_, credential := codexAccessSnapshot(t)
		if err := writeCredential(l.codexAuth, credential); err != nil {
			t.Fatal(err)
		}
		got, err := b.RecoverReview(t.Context(), id)
		if err != nil || got.EndedBy != EndedByLost {
			t.Fatalf("RecoverReview = %+v, %v; want the run ended lost", got, err)
		}
		if exists(t, l.codexAuth) {
			t.Fatal("recovery left the staged credential")
		}
	})
}

func TestCodexReviewWithNoPinnedCLIStagesNothing(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
	if _, err := b.CodexReview(t.Context(), codexReviewRequest(t, "run-no-codex")); !errors.Is(err, ErrNoCodexCLI) {
		t.Fatalf("CodexReview = %v, want ErrNoCodexCLI", err)
	}
	if exists(t, layoutFor(cfg.RunsRoot, "run-no-codex").dir) {
		t.Fatal("a refused Codex review left a run directory")
	}
}

func TestASupervisorRefusesATokenPipeForACodexReview(t *testing.T) {
	t.Parallel()
	cfg := codexConfig(t)
	const id = "run-codex-pipe"
	b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
	l, err := b.claimLaunch(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(l.request, supervisorRequest{
		Version: requestVersion, RunID: id, Kind: kindCodexReview, CodexRelay: &codexRelayRequest{Upstream: codexUpstream},
		Canary: supervisedProcess{Argv: []string{canaryProgram}}, Program: supervisedProcess{Argv: []string{cfg.CodexCLI}},
		StallLimit: 1, EndGrace: 1, EndProofTimeout: 1,
	}); err != nil {
		t.Fatal(err)
	}
	secret, err := secretPipe([]byte("the-token"))
	if err != nil {
		t.Fatal(err)
	}
	s := superviseEnv{l: l, runID: id, secret: secret}
	var said strings.Builder
	if status := s.supervise(t.Context(), &said); status != supervisorFailed ||
		!strings.Contains(said.String(), "takes no token") {
		t.Fatalf("supervise = %d, %q; want a refused pipe", status, said.String())
	}
}

func TestCodexReviewRefusesArgumentsThatReopenTheCLI(t *testing.T) {
	t.Parallel()
	cfg := codexConfig(t)
	for name, args := range map[string][]string{
		"a resumed session":   {"exec", "resume", "--last"},
		"an enabled feature":  append(codexFixtureArgs(), "--enable", "view_image"),
		"its own model list":  append(codexFixtureArgs(), "-c", "model_catalog_json=/tmp/x.json"),
		"a feature override":  append(codexFixtureArgs(), "--config=features.apply_patch_freeform=true"),
		"another provider":    append(codexFixtureArgs(), "-c", `model_provider="elsewhere"`),
		"a spaced provider":   append(codexFixtureArgs(), "-c", `model_provider ="elsewhere"`),
		"an attached profile": append(codexFixtureArgs(), "-popen"),
		"a profile":           append(codexFixtureArgs(), "--profile", "open"),
		"user configuration":  slices.DeleteFunc(codexFixtureArgs(), func(a string) bool { return a == "--ignore-user-config" }),
		"a persisted session": slices.DeleteFunc(codexFixtureArgs(), func(a string) bool { return a == "--ephemeral" }),
		"two models":          append(codexFixtureArgs(), "--model", "other"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			id := "run-" + strings.ReplaceAll(name, " ", "-")
			b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
			b.codexModels = func(context.Context) ([]byte, error) {
				t.Error("the cordon sealed a model list for refused arguments")
				return nil, errors.New("unreachable")
			}
			req := codexReviewRequest(t, id)
			req.Args = args
			if _, err := b.CodexReview(t.Context(), req); err == nil {
				t.Fatal("CodexReview accepted the arguments")
			}
			if exists(t, layoutFor(cfg.RunsRoot, id).dir) {
				t.Fatal("a refused Codex review left a run directory")
			}
		})
	}
}

func TestCodexReviewWithAnUnprovenToolClosureStagesNothing(t *testing.T) {
	t.Parallel()
	cfg := codexConfig(t)
	const id = "run-codex-open"
	launcher := &fakeLauncher{host: newFakeHost(), script: func(processSpec, *fakeProcess) {
		t.Error("a process started after the closure probe failed")
	}}
	b := fakeBackend(t, cfg, launcher)
	calls := 0
	b.proveCodexClosure = func(context.Context, []byte, string) error {
		calls++
		return errors.New("model request 0 offered the tool \"apply_patch\"")
	}
	for range 2 {
		if _, err := b.CodexReview(t.Context(), codexReviewRequest(t, id)); !errors.Is(err, ErrCodexClosure) {
			t.Fatalf("CodexReview = %v, want ErrCodexClosure", err)
		}
	}
	if calls != 2 {
		t.Fatalf("the closure was probed %d times, want once per launch until it passes", calls)
	}
	if exists(t, layoutFor(cfg.RunsRoot, id).dir) {
		t.Fatal("a refused Codex review left a run directory")
	}
}

const (
	codexCommandDeclarations = `{"type":"function","name":"exec_command","description":"d","strict":false,"parameters":{}},` +
		`{"type":"function","name":"write_stdin","description":"d","strict":false,"parameters":{}}`
	codexUserDeclaration = `{"type":"namespace","name":"message_user","description":"d","tools":[` +
		`{"type":"function","name":"request_user_input","description":"d","strict":false,"parameters":{}}]}`
	codexApprovedTopLevel  = codexCommandDeclarations + "," + codexUserDeclaration
	codexApprovedNested    = `{"type":"namespace","name":"functions","description":"","tools":[` + codexCommandDeclarations + `]},` + codexUserDeclaration
	codexCollaborationTool = `{"type":"namespace","name":"collaboration","description":"d","tools":[` +
		`{"type":"function","name":"spawn_agent","description":"d","strict":false,"parameters":{}}]}`
)

func codexRequestBody(topLevel, nested, output string) string {
	tools, input := "", []string{}
	if topLevel != "" {
		tools = `"tools":[` + topLevel + `],`
	}
	if nested != "" {
		input = append(input, `{"type":"additional_tools","id":"a","role":"developer","tools":[`+nested+`]}`)
	}
	input = append(input, `{"type":"message","role":"user","content":[{"type":"input_text","text":"{\"type\":\"additional_tools\",\"tools\":[]}"}]}`)
	if output != "" {
		input = append(input,
			`{"type":"function_call","name":"exec_command","call_id":"call0","arguments":"{}"}`,
			`{"type":"function_call_output","call_id":"call0","output":`+strconv.Quote(output)+`}`)
	}
	return `{"model":"gpt-fixture",` + tools + `"tool_choice":"auto","input":[` + strings.Join(input, ",") + `]}`
}

func codexClosureVerdict(first, second string) error {
	const token, nonce = "inert-token", "inert-nonce"
	s := &codexStandIn{requests: []codexStandInRequest{
		{Authorization: "Bearer " + token, Body: []byte(first)},
		{Authorization: "Bearer " + token, Body: []byte(second)},
	}}
	return s.verdict(token, nonce)
}

func TestTheClosureVerdictReadsEveryToolOfferOfEveryRequest(t *testing.T) {
	t.Parallel()
	const ran = "inert-nonce"
	for name, body := range map[string][2]string{
		"offered at the top level": {codexRequestBody(codexApprovedTopLevel, "", ""), codexRequestBody(codexApprovedTopLevel, "", ran)},
		"offered in the input":     {codexRequestBody("", codexApprovedNested, ""), codexRequestBody("", codexApprovedNested, ran)},
	} {
		if err := codexClosureVerdict(body[0], body[1]); err != nil {
			t.Errorf("%s: the approved tools were refused: %v", name, err)
		}
	}
	approved := codexRequestBody(codexApprovedTopLevel, "", "")
	beside := func(nested string) string { return codexRequestBody(codexApprovedTopLevel, nested, ran) }
	for name, tc := range map[string]struct{ second, want string }{
		"a collaboration namespace in the input": {beside(codexCollaborationTool), `offered the tool "collaboration.spawn_agent"`},
		"an unapproved member of an approved namespace": {
			beside(`{"type":"namespace","name":"message_user","tools":[{"type":"function","name":"send_file"}]}`), `"message_user.send_file"`,
		},
		"an approved name in an unapproved namespace": {
			beside(`{"type":"namespace","name":"elsewhere","tools":[{"type":"function","name":"exec_command"}]}`), `"elsewhere.exec_command"`,
		},
		"a code mode tool":            {beside(`{"type":"custom","name":"exec"}`), `offered "exec" as the unknown kind "custom"`},
		"one tool in both containers": {beside(codexApprovedNested), `offered the tool "exec_command" twice`},
		"a namespace in a namespace": {
			beside(`{"type":"namespace","name":"functions","tools":[` + codexCollaborationTool + `]}`), `the unknown kind "namespace"`,
		},
		"a namespace with no members":   {beside(`{"type":"namespace","name":"functions"}`), "named no tools"},
		"a function with members":       {beside(`{"type":"function","name":"write_stdin","tools":[]}`), "declared tools of its own"},
		"a declaration's unknown field": {beside(`{"type":"function","name":"write_stdin","members":[]}`), "unreadable model request"},
		"an input item of an unknown kind": {
			strings.Replace(beside(codexCollaborationTool), `"additional_tools"`, `"more_tools"`, 1), `the unknown kind "more_tools"`,
		},
		"a message that declares tools": {
			strings.Replace(beside(codexCollaborationTool), `"additional_tools"`, `"message"`, 1), "a message declared tools",
		},
		"an unknown request field": {
			strings.Replace(beside(""), `"tool_choice"`, `"more_tools":[],"tool_choice"`, 1), "unreadable model request",
		},
		"a message part that declares tools": {
			strings.Replace(beside(""), `"type":"input_text"`, `"tools":[],"type":"input_text"`, 1), "unreadable model request",
		},
		"a declaration's unknown sibling": {
			strings.Replace(beside(codexApprovedNested), `"role":"developer"`, `"more_tools":[]`, 1), "unreadable model request",
		},
		"metadata that declares tools": {
			strings.Replace(beside(""), `"tool_choice"`, `"client_metadata":{"tools":[]},"tool_choice"`, 1), "unreadable model request",
		},
		"a tool choice that declares tools": {
			strings.Replace(beside(""), `"tool_choice":"auto"`, `"tool_choice":{"type":"web_search"}`, 1), "unreadable model request",
		},
		"a forced tool choice": {
			strings.Replace(beside(""), `"tool_choice":"auto"`, `"tool_choice":"required"`, 1), `the unknown tool choice "required"`,
		},
		"no command tool":           {codexRequestBody(codexUserDeclaration, "", ran), "offered no command tool"},
		"a command that didn't run": {codexRequestBody(codexApprovedTopLevel, "", "refused"), "command did not run"},
	} {
		if err := codexClosureVerdict(approved, tc.second); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: verdict = %v, want a refusal naming %s", name, err, tc.want)
		}
	}
}

func TestTheSealedModelListClosesEveryModelsExtraTools(t *testing.T) {
	t.Parallel()
	sealed, err := sealCodexCatalog([]byte(fixtureCodexModels))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"models":[{"apply_patch_tool_type":null,"context_window":272000,"experimental_supported_tools":[],` +
		`"input_modalities":["text"],"multi_agent_version":null,"slug":"gpt-fixture","supports_search_tool":false,"tool_mode":null}]}`
	if string(sealed) != want {
		t.Fatalf("sealed = %s, want %s", sealed, want)
	}
	for _, raw := range []string{"", `{"models":[]}`, `{"models":[{"slug":""}]}`, `{"models":[{}]} {}`} {
		if _, err := sealCodexCatalog([]byte(raw)); !errors.Is(err, ErrCodexClosure) {
			t.Errorf("sealCodexCatalog(%q) = %v, want ErrCodexClosure", raw, err)
		}
	}
}

func codexWriteRequest(t *testing.T, id string) CodexWriteRequest {
	t.Helper()
	snapshot, _ := codexAccessSnapshot(t)
	return CodexWriteRequest{
		Class: domain.BackendCordonedHostProcess, RunID: id, Repository: "owner/repo", BaseRef: "main",
		BaseSHA: "0123456789abcdef0123456789abcdef01234567", Prompt: []byte("make the change"),
		Instructions: []byte("# Writer instructions\n"), Args: codexFixtureArgs(), Credential: snapshot,
	}
}

func TestACodexWriterExportsItsWorktreeOnlyAfterASuccessfulEnd(t *testing.T) {
	t.Parallel()
	cfg := codexConfig(t)
	for _, code := range []int{0, 1} {
		id := fmt.Sprintf("run-codex-writer-%d", code)
		l := layoutFor(cfg.RunsRoot, id)
		synctest.Test(t, func(t *testing.T) {
			var dir string
			var stdin []byte
			launcher := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
				if slices.Contains(spec.argv, probeVerb[len(probeVerb)-1]) {
					passingProbe(spec, p)
					return
				}
				dir = spec.dir
				stdin, _ = io.ReadAll(spec.stdin)
				writeIn(t, spec.dir, "src/change.txt", "the change\n")
				_, _ = io.WriteString(spec.stdout, "{\"type\":\"turn.completed\"}\n")
				p.exit(code)
			}}
			b := fakeBackend(t, cfg, launcher)
			got, err := b.CodexWrite(t.Context(), codexWriteRequest(t, id))
			if err != nil || got.ExitCode != code {
				t.Fatalf("CodexWrite = %+v, %v", got, err)
			}
			if dir != l.worktree || string(stdin) != "make the change" {
				t.Fatalf("the writer ran in %s reading %q, want the seeded worktree and the prompt on stdin", dir, stdin)
			}
			if exists(t, l.codexAuth) {
				t.Fatal("the staged credential outlived the writer")
			}
			res, err := b.Export(t.Context(), exportRequest(id))
			if code != 0 {
				if !errors.Is(err, ErrNotExportable) {
					t.Fatalf("Export of a failed writer = %v, want ErrNotExportable", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Export: %v", err)
			}
			if !slices.ContainsFunc(res.Manifest.Entries, func(e export.Entry) bool { return e.Path == "src/change.txt" }) {
				t.Fatalf("manifest = %+v, want the writer's change", res.Manifest.Entries)
			}
		})
	}
	for _, args := range [][]string{
		{"exec", "resume", "--last", "--ephemeral", "--ignore-user-config", "--ignore-rules", "-m", "gpt-fixture"},
		{"exec", "fork", "01a28c02-ed88-7de2-85f7-9c32a4890000", "--ephemeral", "--ignore-user-config", "--ignore-rules", "-m", "gpt-fixture"},
		{"exec", "--ephemeral", "--ignore-user-config", "--ignore-rules", "-m", "gpt-fixture", "--"},
	} {
		req := codexWriteRequest(t, "run-codex-resume")
		req.Args = args
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		if _, err := b.CodexWrite(t.Context(), req); err == nil || exists(t, layoutFor(cfg.RunsRoot, req.RunID).dir) {
			t.Fatalf("CodexWrite accepted %q: %v", args, err)
		}
	}
}
