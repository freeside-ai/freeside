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

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const authAddTestToken = "sk-ant-" + "oat01-command-fixture-0123456789abcdef"

type fakeTerminal struct{ restored int }

func (f *fakeTerminal) claim(io.Reader, io.Writer, io.Writer) (cordon.Terminal, func() error, error) {
	return cordon.Terminal{}, func() error { f.restored++; return nil }, nil
}

func noTerminal(io.Reader, io.Writer, io.Writer) (cordon.Terminal, func() error, error) {
	return cordon.Terminal{}, nil, cordon.ErrNoTerminal
}

type fakeConsole struct {
	tier     string
	err      error
	signedIn []cordon.AntigravityHome
	removed  []cordon.AntigravityHome
}

func (c *fakeConsole) SignInAntigravity(
	_ context.Context, home cordon.AntigravityHome, _ string, _ cordon.Terminal,
) (string, error) {
	c.signedIn = append(c.signedIn, home)
	return c.tier, c.err
}

func (c *fakeConsole) RemoveAntigravityHome(home cordon.AntigravityHome) error {
	c.removed = append(c.removed, home)
	return nil
}

func antigravityTestDeps(terminal antigravityTerminalFunc, console antigravityConsole) antigravityDeps {
	return antigravityDeps{
		terminal: terminal,
		console: func(context.Context, *store.Store, string) (antigravityConsole, error) {
			return console, nil
		},
	}
}

func authAddTestDeps() authAddDeps {
	return authAddDeps{
		codexRefresher: &commandCodexAuthRefresher{},
		antigravity:    antigravityTestDeps((&fakeTerminal{}).claim, &fakeConsole{}),
	}
}

func antigravityAuthAddArgs(dbPath string) []string {
	return []string{
		"-db", dbPath, "-client", "antigravity_cli", "-auth-identity", "google-main",
		"-route", "google-antigravity", "-cost-owner", "operator",
		"-account", "acct-fixture-0003", "-agent-cli", "/opt/agy/bin/agy",
		"-approve-calls", "review", "-telemetry-off",
	}
}

const (
	enrollingClaudeCLI = `case "$*" in
*--input-format*)
	cat >/dev/null
	echo '{"type":"control_response","response":{"subtype":"success","request_id":"freeside-model-discovery","response":{"models":[{"value":"opus","displayName":"Opus 5.5"}]}}}'
	;;
*)
	echo '{"type":"result","subtype":"success","is_error":false,"result":"ok"}'
	;;
esac
`
	enrollingClaudeCLIWithoutModels = `case "$*" in
*--input-format*) exit 1 ;;
*) echo '{"type":"result","subtype":"success","is_error":false,"result":"ok"}' ;;
esac
`
	unavailableClaudeCLI = `echo '{"type":"result","subtype":"success","is_error":true,"result":"API Error: 529 Overloaded"}'
exit 1
`
)

func claudeAuthAddArgs(t *testing.T, dbPath, cliBody string) []string {
	t.Helper()
	cli := filepath.Join(t.TempDir(), "claude")
	script := []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo '2.1.346 (Claude Code)'; exit 0; fi\n" + cliBody)
	execfixture.Write(t, cli, script, 0o700)
	return []string{
		"-db", dbPath, "-client", "claude_code", "-auth-identity", "claude-main",
		"-route", "anthropic-subscription", "-cost-owner", "operator",
		"-account", "acct-fixture-0002", "-auth-volume", "freeside-claude-main-auth",
		"-state-dir", filepath.Dir(dbPath), "-agent-cli", cli,
		"-agent-cli-sha256", contentaddr.Sum(script)[len("sha256:"):],
	}
}

func flagValue(args []string, flag string) string { return args[slices.Index(args, flag)+1] }

func TestAuthAddCodexEnrollsAndListsTheEnrollment(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	inputRoot, storeRoot := filepath.Join(root, "input"), filepath.Join(root, "store")
	for _, dir := range []string{inputRoot, storeRoot} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	inputPath, storePath := filepath.Join(inputRoot, "auth.json"), filepath.Join(storeRoot, "auth.json")
	writeCodexLoginWithAccount(t, inputPath)
	var stdout, stderr bytes.Buffer
	seedTemplateStore(t, dbPath)
	err := runAuthAddCommand(context.Background(), []string{
		"-db", dbPath, "-client", "codex_cli", "-auth-identity", "codex-primary",
		"-route", "openai-subscription", "-cost-owner", "operator", "-project", "project-1",
		"-input-root", inputRoot, "-input-file", inputPath,
		"-auth-store-root", storeRoot, "-auth-store", storePath,
	}, nil, &stdout, &stderr, authAddTestDeps())
	if err != nil {
		t.Fatalf("auth add: %v; stderr = %s", err, stderr.String())
	}
	var result credential.CodexAuthEnrollmentResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode %q: %v", stdout.String(), err)
	}
	if result.EnrollmentID != "codex-primary/codex_cli" || result.AttentionItemID == "" {
		t.Fatalf("result = %+v", result)
	}

	listed := runAuthListForTest(t, dbPath)
	if len(listed.Identities) != 1 {
		t.Fatalf("identities = %+v", listed.Identities)
	}
	identity := listed.Identities[0]
	if identity.ID != "codex-primary" || identity.Label != "****0001" || identity.CostOwner != "operator" ||
		!identity.Interim || len(identity.Enrollments) != 1 {
		t.Fatalf("listed identity = %+v", identity)
	}
	enrollment := identity.Enrollments[0]
	if enrollment.ID != "codex-primary/codex_cli" || enrollment.Route != "openai-subscription" ||
		enrollment.Generation == nil || *enrollment.Generation != 1 ||
		enrollment.TokenExpiry == nil || !enrollment.TokenExpiry.Equal(result.AccessTokenExpiresAt) {
		t.Fatalf("listed enrollment = %+v", enrollment)
	}
	raw := runAuthListRawForTest(t, dbPath)
	if strings.Contains(raw, "acct-fixture-0001") || strings.Contains(raw, "rotated-refresh") {
		t.Fatalf("auth list leaks the account binding or a token: %s", raw)
	}
}

func writeCodexLoginWithAccount(t *testing.T, path string) {
	t.Helper()
	var input map[string]any
	if err := json.Unmarshal(commandCodexAuth("operator-refresh"), &input); err != nil {
		t.Fatal(err)
	}
	input["tokens"].(map[string]any)["account_id"] = "acct-fixture-0001"
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func codexAuthAddArgs(t *testing.T, dbPath string) (args []string, storeRoot, storePath string) {
	t.Helper()
	root := t.TempDir()
	inputRoot, storeRoot := filepath.Join(root, "input"), filepath.Join(root, "store")
	for _, dir := range []string{inputRoot, storeRoot} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	storeRoot, err := filepath.EvalSymlinks(storeRoot)
	if err != nil {
		t.Fatal(err)
	}
	inputPath, storePath := filepath.Join(inputRoot, "auth.json"), filepath.Join(storeRoot, "auth.json")
	var input map[string]any
	if err := json.Unmarshal(commandCodexAuth("operator-refresh"), &input); err != nil {
		t.Fatal(err)
	}
	input["tokens"].(map[string]any)["account_id"] = "acct-fixture-0001"
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inputPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{
		"-db", dbPath, "-client", "codex_cli", "-auth-identity", "codex-primary",
		"-route", "openai-subscription", "-cost-owner", "operator", "-project", "project-1",
		"-input-root", inputRoot, "-input-file", inputPath,
		"-auth-store-root", storeRoot, "-auth-store", storePath,
	}, storeRoot, storePath
}

func TestAuthAddAdoptsTheStoreEnrollCodexEnrolled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	inputRoot, storeRoot := filepath.Join(root, "input"), filepath.Join(root, "store")
	for _, dir := range []string{inputRoot, storeRoot} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	inputPath, storePath := filepath.Join(inputRoot, "auth.json"), filepath.Join(storeRoot, "auth.json")
	writeCodexLoginWithAccount(t, inputPath)
	seedTemplateStore(t, dbPath)
	storeFlags := []string{
		"-db", dbPath, "-project", "project-1", "-auth-identity", "codex-primary",
		"-input-root", inputRoot, "-input-file", inputPath,
		"-auth-store-root", storeRoot, "-auth-store", storePath,
	}
	refresher := &commandCodexAuthRefresher{}
	var stdout, stderr bytes.Buffer
	if err := runEnrollCodexCommandWithRefresher(ctx, storeFlags, &stdout, &stderr, refresher); err != nil {
		t.Fatalf("enroll-codex: %v; stderr = %s", err, stderr.String())
	}
	live, err := os.ReadFile(storePath) //nolint:gosec // G304: test-owned store path
	if err != nil {
		t.Fatal(err)
	}
	liveDigest := domain.Digest(contentaddr.Sum(live))
	wantStorePath, err := filepath.EvalSymlinks(storePath)
	if err != nil {
		t.Fatal(err)
	}

	deps := authAddTestDeps()
	deps.codexRefresher = refresher
	addArgs := append([]string{
		"-client", "codex_cli", "-route", "openai-subscription", "-cost-owner", "operator",
	}, storeFlags...)
	var listings []string
	for _, verb := range []string{"recorded", "reused"} {
		stdout.Reset()
		stderr.Reset()
		if err := runAuthAddCommand(ctx, addArgs, nil, &stdout, &stderr, deps); err != nil {
			t.Fatalf("auth add (%s): %v; stderr = %s", verb, err, stderr.String())
		}
		var result credential.CodexAuthEnrollmentResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatalf("decode %q: %v", stdout.String(), err)
		}
		if result.EnrollmentID != "codex-primary/codex_cli" || result.AuthStorePath != wantStorePath ||
			result.AuthStoreDigest != liveDigest || result.AttentionItemID != "" {
			t.Fatalf("auth add (%s) result = %+v", verb, result)
		}
		if note := stderr.String(); !strings.Contains(note, verb) ||
			!strings.Contains(note, "did not use the login at -input-file") ||
			!strings.Contains(note, "the next daemon start with a Codex reviewer discovers the models for [codex-primary/codex_cli]") {
			t.Fatalf("auth add (%s) stderr = %q", verb, note)
		}
		listings = append(listings, runAuthListRawForTest(t, dbPath))
	}
	if listings[0] != listings[1] {
		t.Fatalf("rerun changed auth list:\n%s\n%s", listings[0], listings[1])
	}
	otherRoute := slices.Clone(addArgs)
	otherRoute[slices.Index(otherRoute, "openai-subscription")] = "openai-other"
	if err := runAuthAddCommand(ctx, otherRoute, nil, io.Discard, io.Discard, deps); err == nil ||
		!strings.Contains(err.Error(), `route "openai-subscription", not "openai-other"`) {
		t.Fatalf("rerun on another route = %v, want a refusal", err)
	}

	if refresher.calls != 1 {
		t.Fatalf("refresh calls = %d, want enroll-codex's one", refresher.calls)
	}
	after, err := os.ReadFile(storePath) //nolint:gosec // G304: test-owned store path
	if err != nil || !bytes.Equal(after, live) {
		t.Fatalf("live store changed: %v", err)
	}
	listed := runAuthListForTest(t, dbPath)
	if len(listed.Identities) != 1 || len(listed.Identities[0].Enrollments) != 1 {
		t.Fatalf("identities = %+v", listed.Identities)
	}
	enrollment := listed.Identities[0].Enrollments[0]
	if enrollment.ID != "codex-primary/codex_cli" || enrollment.Generation == nil || *enrollment.Generation != 1 {
		t.Fatalf("listed enrollment = %+v", enrollment)
	}
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	_, generation, found, err := credential.NewStoreAdoption(st).Enrolled(ctx, "codex-primary", domain.HarnessClientCodexCLI)
	if err != nil || !found || *generation.StoreManifestDigest != liveDigest {
		t.Fatalf("enrolled generation = %+v, %t, %v; want the live store's digest", generation, found, err)
	}
	if needs, err := credential.NewCodexAuthStore(st, time.Now).NeedsCodexAuthReenrollment(ctx, "codex-primary"); err != nil || needs {
		t.Fatalf("hold after auth add = %t, %v", needs, err)
	}
}

func TestAuthAddClaudeEnrollsOnTheHost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cli       string
		catalogue bool
	}{
		"with its models":    {enrollingClaudeCLI, true},
		"without its models": {enrollingClaudeCLIWithoutModels, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			seedTemplateStore(t, dbPath)
			args := claudeAuthAddArgs(t, dbPath, tc.cli)
			deps := authAddTestDeps()
			var stdout, stderr bytes.Buffer
			if err := runAuthAddCommand(t.Context(), args, strings.NewReader(authAddTestToken+"\n"),
				&stdout, &stderr, deps); err != nil {
				t.Fatalf("auth add: %v; stderr = %s", err, stderr.String())
			}
			var result credential.ClaudeEnrollmentResult
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("decode %q: %v", stdout.String(), err)
			}
			if result.EnrollmentID != "claude-main/claude_code" {
				t.Fatalf("result = %+v", result)
			}
			tokens, err := claudetoken.OpenReadOnly(daemoncompose.ClaudeTokenStoreDir(flagValue(args, "-state-dir")))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tokens.Read("freeside-claude-main-auth"); err != nil {
				t.Fatalf("host entry = %v, want the enrolled token", err)
			}
			enrollment := runAuthListForTest(t, dbPath).Identities[0].Enrollments[0]
			if enrollment.Generation == nil || *enrollment.Generation != 1 {
				t.Fatalf("listed enrollment = %+v", enrollment)
			}
			if (enrollment.ModelCatalog != nil) != tc.catalogue ||
				strings.Contains(stderr.String(), "warning: model discovery") == tc.catalogue {
				t.Fatalf("catalog = %+v, stderr = %q", enrollment.ModelCatalog, stderr.String())
			}
			for _, text := range []string{stdout.String(), stderr.String(), runAuthListRawForTest(t, dbPath)} {
				if strings.Contains(text, authAddTestToken) {
					t.Fatal("auth add leaked the token")
				}
			}
		})
	}
}

func TestAuthAddClaudeRefusesAStateDirWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stateDir, otherRoot := filepath.Join(root, "daemon"), t.TempDir()
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(stateDir, "freeside.db")
	seedTemplateStore(t, dbPath)
	seedTemplateStore(t, filepath.Join(otherRoot, "freeside.db"))
	othersToken := strings.Repeat("o", 40)
	tokens, err := claudetoken.Open(daemoncompose.ClaudeTokenStoreDir(otherRoot))
	if err != nil {
		t.Fatal(err)
	}
	if err := tokens.Write("freeside-claude-main-auth", []byte(othersToken), nil); err != nil {
		t.Fatal(err)
	}
	for name, wrong := range map[string]string{"another root's": otherRoot, "the parent": root} {
		args := claudeAuthAddArgs(t, dbPath, enrollingClaudeCLI)
		args[slices.Index(args, "-state-dir")+1] = wrong
		err := runAuthAddCommand(t.Context(), args, strings.NewReader(authAddTestToken+"\n"),
			io.Discard, io.Discard, authAddTestDeps())
		if err == nil || !strings.Contains(err.Error(), "is not the directory that holds the -db database") {
			t.Errorf("auth add with %s state directory = %v, want it refused", name, err)
		}
	}
	if entry, err := tokens.Read("freeside-claude-main-auth"); err != nil || string(entry.Token) != othersToken {
		t.Errorf("the other root's entry changed: %v", err)
	}
	if _, err := os.Stat(daemoncompose.ClaudeTokenStoreDir(root)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused enrollment made a token store: %v", err)
	}
	if listed := runAuthListForTest(t, dbPath); len(listed.Identities) != 0 {
		t.Errorf("a refused enrollment recorded %+v", listed.Identities)
	}
}

func TestAuthAddClaudeFailureLeavesARetryableEnrollment(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	var stdout, stderr bytes.Buffer
	seedTemplateStore(t, dbPath)
	err := runAuthAddCommand(context.Background(), claudeAuthAddArgs(t, dbPath, unavailableClaudeCLI),
		strings.NewReader(authAddTestToken+"\n"), &stdout, &stderr, authAddTestDeps())
	if !errors.Is(err, credential.ErrClaudeProviderUnavailable) {
		t.Fatalf("auth add = %v, want the provider failure", err)
	}
	for _, text := range []string{err.Error(), stdout.String(), stderr.String()} {
		if strings.Contains(text, authAddTestToken) {
			t.Fatalf("token leaked into %q", text)
		}
	}
	listed := runAuthListForTest(t, dbPath)
	if len(listed.Identities) != 1 || len(listed.Identities[0].Enrollments) != 1 {
		t.Fatalf("listed = %+v", listed)
	}
	identity := listed.Identities[0]
	enrollment := identity.Enrollments[0]
	if identity.Provider != "claude" || identity.Label != "****0002" ||
		enrollment.AuthMethod != "setup_token" || enrollment.Generation != nil ||
		enrollment.TokenExpiry != nil || enrollment.RecordedAt != nil {
		t.Fatalf("listed identity = %+v, enrollment = %+v", identity, enrollment)
	}
}

func TestAuthAddAntigravityFailureLeavesARetryableEnrollment(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	deps := authAddTestDeps()
	terminal, console := &fakeTerminal{}, &fakeConsole{err: errors.New("the CLI gave up")}
	deps.antigravity = antigravityTestDeps(terminal.claim, console)
	var stderr bytes.Buffer
	err := runAuthAddCommand(context.Background(), antigravityAuthAddArgs(dbPath), strings.NewReader(""),
		io.Discard, &stderr, deps)
	if err == nil || !strings.Contains(err.Error(), "the CLI gave up") {
		t.Fatalf("auth add = %v, want the sign-in failure", err)
	}
	if terminal.restored != 1 || !strings.Contains(stderr.String(), "sign in") {
		t.Fatalf("restored %d times; stderr = %q", terminal.restored, stderr.String())
	}
	listed := runAuthListForTest(t, dbPath)
	if len(listed.Identities) != 1 || len(listed.Identities[0].Enrollments) != 1 {
		t.Fatalf("listed = %+v", listed)
	}
	identity := listed.Identities[0]
	enrollment := identity.Enrollments[0]
	if identity.Provider != "google" || identity.Label != "****0003" ||
		enrollment.HarnessClient != domain.HarnessClientAntigravityCLI ||
		enrollment.AuthMethod != domain.AuthMethodCLIHeld || enrollment.Generation != nil {
		t.Fatalf("listed identity = %+v, enrollment = %+v", identity, enrollment)
	}
}

func TestAuthAddAntigravityRecordsTheHomeItSignedIn(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	deps := authAddTestDeps()
	console := &fakeConsole{tier: "pro"}
	deps.antigravity = antigravityTestDeps((&fakeTerminal{}).claim, console)
	var stdout, stderr bytes.Buffer
	if err := runAuthAddCommand(context.Background(), antigravityAuthAddArgs(dbPath), strings.NewReader(""),
		&stdout, &stderr, deps); err != nil {
		t.Fatalf("auth add: %v", err)
	}
	var result daemoncompose.AntigravitySignInResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout = %q: %v", stdout.String(), err)
	}
	if len(console.signedIn) != 1 || len(console.removed) != 0 || result.AuthStoreVolume != console.signedIn[0].Locator() ||
		result.ExecutionHostID != domain.DaemonHostID || !strings.Contains(stderr.String(), "plan tier: pro") {
		t.Fatalf("result = %+v, console = %+v, stderr = %q", result, console, stderr.String())
	}
	if err := antigravityReviewApproval(t, dbPath, result.EnrollmentID); err != nil {
		t.Fatalf("gate after auth add = %v, want approved", err)
	}
}

func TestAuthAddAntigravityRequiresATerminal(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	deps := authAddTestDeps()
	deps.antigravity.terminal = noTerminal
	err := runAuthAddCommand(context.Background(), antigravityAuthAddArgs(dbPath), strings.NewReader(""),
		io.Discard, io.Discard, deps)
	if !errors.Is(err, cordon.ErrNoTerminal) {
		t.Fatalf("auth add = %v, want %v", err, cordon.ErrNoTerminal)
	}
	if _, statErr := os.Stat(dbPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("refused run still created the store: %v", statErr)
	}
}

func TestAuthAddClaudeRefusesABadTokenBeforeTouchingTheStore(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	apiKey := "sk-ant-api03-" + strings.Repeat("k", 40)
	err := runAuthAddCommand(context.Background(), claudeAuthAddArgs(t, dbPath, enrollingClaudeCLI),
		strings.NewReader(apiKey), io.Discard, io.Discard, authAddTestDeps())
	if err == nil || strings.Contains(err.Error(), apiKey) {
		t.Fatalf("auth add = %v, want a refusal that does not echo the input", err)
	}
	if _, statErr := os.Stat(dbPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("refused token still created the store: %v", statErr)
	}
}

func TestAuthAddRequiresEachClientsFlags(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	without := func(args []string, flag string) []string {
		i := slices.Index(args, flag)
		return slices.Concat(args[:i], args[i+2:])
	}
	claude := claudeAuthAddArgs(t, dbPath, enrollingClaudeCLI)
	antigravity := antigravityAuthAddArgs(dbPath)
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no client":           {without(claude, "-client"), "-client is required"},
		"unknown client":      {append(without(claude, "-client"), "-client", "gemini"), `"gemini" is not`},
		"antigravity account": {without(antigravity, "-account"), "-account is required"},
		"antigravity cli":     {without(antigravity, "-agent-cli"), "-agent-cli is required"},
		"antigravity telemetry": {
			slices.DeleteFunc(slices.Clone(antigravity), func(arg string) bool { return arg == "-telemetry-off" }),
			"-telemetry-off is required",
		},
		"antigravity home at this console": {
			append(slices.Clone(antigravity), "-home", cordon.NewAntigravityHome().Locator()), "-home names a home signed in on another host",
		},
		"antigravity approval": {without(antigravity, "-approve-calls"), "-approve-calls is required"},
		"antigravity unknown kind": {
			append(without(antigravity, "-approve-calls"), "-approve-calls", "review,shell"),
			"unknown Antigravity call kind",
		},
		"claude approval": {append(claude, "-approve-calls", "review"), "apply only to antigravity_cli"},
		"no route":        {without(claude, "-route"), "-route is required"},
		"claude account":  {without(claude, "-account"), "-account is required"},
		"claude volume":   {without(claude, "-auth-volume"), "-auth-volume is required"},
		"claude state":    {without(claude, "-state-dir"), "-state-dir is required"},
		"claude state absent": {
			append(without(claude, "-state-dir"), "-state-dir", filepath.Join(t.TempDir(), "absent")),
			"state directory",
		},
		"claude cli":     {without(claude, "-agent-cli"), "-agent-cli is required"},
		"claude cli pin": {without(claude, "-agent-cli-sha256"), "-agent-cli-sha256 is required"},
		"claude relative cli": {
			append(without(claude, "-agent-cli"), "-agent-cli", "bin/claude"), "-agent-cli must be an absolute path",
		},
		"claude short pin": {
			append(without(claude, "-agent-cli-sha256"), "-agent-cli-sha256", "abcd"),
			"-agent-cli-sha256 must be 64 hexadecimal digits",
		},
		"claude wrong pin": {
			append(without(claude, "-agent-cli-sha256"), "-agent-cli-sha256", strings.Repeat("0", 64)),
			"-agent-cli:",
		},
		"antigravity relative cli": {
			append(without(antigravity, "-agent-cli"), "-agent-cli", "bin/agy"), "-agent-cli must be an absolute path",
		},
		"codex input": {
			[]string{"-db", dbPath, "-client", "codex_cli", "-auth-identity", "a", "-route", "r"},
			"-project is required",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAuthAddCommand(context.Background(), tc.args, strings.NewReader(authAddTestToken),
				io.Discard, io.Discard, authAddTestDeps())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("auth add = %v, want %q", err, tc.want)
			}
			if _, statErr := os.Stat(dbPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("refused flags still opened the store: %v", statErr)
			}
		})
	}
}

func TestReadSetupTokenFromAPipe(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]string{
		"bare": authAddTestToken, "newline": authAddTestToken + "\n", "crlf": authAddTestToken + "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			token, err := readSetupToken(strings.NewReader(input), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if rendered := token.String(); strings.Contains(rendered, authAddTestToken) {
				t.Fatalf("token renders its value: %q", rendered)
			}
		})
	}
	for name, input := range map[string]string{
		"two lines": authAddTestToken + "\n" + authAddTestToken + "\n",
		"oversize":  "sk-ant-oat01-" + strings.Repeat("z", runnerio.MaxSetupTokenBytes+8),
		"empty":     "",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readSetupToken(strings.NewReader(input), io.Discard); err == nil {
				t.Fatal("malformed input accepted")
			}
		})
	}
	if _, err := readSetupToken(nil, io.Discard); err == nil {
		t.Fatal("missing stdin accepted")
	}
}

func TestAuthCommandDispatch(t *testing.T) {
	t.Parallel()
	if err := runAuthCommand(context.Background(), nil, nil, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "usage") {
		t.Fatalf("no subcommand = %v", err)
	}
	if err := runAuthCommand(context.Background(), []string{"remove"}, nil, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), `unknown auth command "remove"`) {
		t.Fatalf("unknown subcommand = %v", err)
	}
}

func TestMaskAccountBinding(t *testing.T) {
	t.Parallel()
	for binding, want := range map[string]string{
		"": "", "short": "****", "12345678": "****", "123456789": "****6789",
		"acct-fixture-0001": "****0001",
	} {
		if got := maskAccountBinding(binding); got != want {
			t.Fatalf("maskAccountBinding(%q) = %q, want %q", binding, got, want)
		}
	}
}

func TestAuthListOnAnEmptyStore(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	st, _, err := openStoreWithTopicKey(context.Background(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if raw := runAuthListRawForTest(t, dbPath); strings.TrimSpace(raw) != `{"identities":[]}` {
		t.Fatalf("empty list = %s", raw)
	}
	if err := runAuthListCommand(context.Background(), []string{"-db", filepath.Join(t.TempDir(), "missing.db")},
		io.Discard, io.Discard); err == nil {
		t.Fatal("auth list created or read a missing store")
	}
}

func runAuthListRawForTest(t *testing.T, dbPath string) string {
	t.Helper()
	var stdout bytes.Buffer
	if err := runAuthListCommand(context.Background(), []string{"-db", dbPath}, &stdout, io.Discard); err != nil {
		t.Fatalf("auth list: %v", err)
	}
	return stdout.String()
}

func runAuthListForTest(t *testing.T, dbPath string) authListOutput {
	t.Helper()
	var listed authListOutput
	if err := json.Unmarshal([]byte(runAuthListRawForTest(t, dbPath)), &listed); err != nil {
		t.Fatal(err)
	}
	return listed
}

func TestParseAntigravityCallApproval(t *testing.T) {
	t.Parallel()
	for value, want := range map[string][]domain.AntigravityCallKind{
		"none":                {},
		"review,proof_launch": {domain.AntigravityCallReview, domain.AntigravityCallProofLaunch},
		"writer":              {domain.AntigravityCallWriter},
		"review,writer":       {domain.AntigravityCallReview, domain.AntigravityCallWriter},
	} {
		if got, err := parseAntigravityCallApproval(value); err != nil || !slices.Equal(got, want) {
			t.Errorf("parse(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
	for _, mixed := range []string{"none,review", "writer,none"} {
		if _, err := parseAntigravityCallApproval(mixed); err == nil ||
			!strings.Contains(err.Error(), "none can't be listed with a kind") {
			t.Errorf("parse(%s) = %v, want the none-with-a-kind refusal", mixed, err)
		}
	}
}

func TestAuthAddRefusesADatabaseADaemonHolds(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	before := runAuthListRawForTest(t, dbPath)
	lock, err := daemonlock.Acquire(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	err = runAuthAddCommand(context.Background(), claudeAuthAddArgs(t, dbPath, enrollingClaudeCLI),
		strings.NewReader(authAddTestToken+"\n"), io.Discard, io.Discard, authAddTestDeps())
	if err == nil || !strings.Contains(err.Error(), "stop the daemon first") {
		t.Fatalf("held database: %v, want the stop-the-daemon refusal", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if after := runAuthListRawForTest(t, dbPath); after != before {
		t.Fatalf("a refused run changed the store:\n%s\n%s", before, after)
	}
}

func TestAuthAddAdoptionKeepsTheIdentitysCostOwnerWhenNoneIsGiven(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	args, _, _ := codexAuthAddArgs(t, dbPath)
	withoutCostOwner := slices.Clone(args)
	i := slices.Index(withoutCostOwner, "-cost-owner")
	withoutCostOwner = append(withoutCostOwner[:i], withoutCostOwner[i+2:]...)
	enrollArgs := slices.Clone(withoutCostOwner)
	for _, flag := range []string{"-client", "-route"} {
		j := slices.Index(enrollArgs, flag)
		enrollArgs = append(enrollArgs[:j], enrollArgs[j+2:]...)
	}
	refresher := &commandCodexAuthRefresher{}
	if err := runEnrollCodexCommandWithRefresher(ctx, enrollArgs, io.Discard, io.Discard, refresher); err != nil {
		t.Fatalf("enroll-codex: %v", err)
	}
	deps := authAddTestDeps()
	deps.codexRefresher = refresher
	if err := runAuthAddCommand(ctx, withoutCostOwner, nil, io.Discard, io.Discard, deps); err == nil ||
		!strings.Contains(err.Error(), "has no cost owner") {
		t.Fatalf("ownerless identity without -cost-owner = %v, want the no-cost-owner refusal", err)
	}
	if err := runAuthAddCommand(ctx, args, nil, io.Discard, io.Discard, deps); err != nil {
		t.Fatalf("auth add with -cost-owner: %v", err)
	}
	var stdout bytes.Buffer
	if err := runAuthAddCommand(ctx, withoutCostOwner, nil, &stdout, io.Discard, deps); err != nil {
		t.Fatalf("owned identity without -cost-owner = %v, want the stored owner kept", err)
	}
	if identity := runAuthListForTest(t, dbPath).Identities[0]; identity.CostOwner != "operator" {
		t.Fatalf("cost owner = %q, want operator", identity.CostOwner)
	}
}

type leakingReader struct{ secret string }

func (r leakingReader) Read([]byte) (int, error) {
	return 0, errors.New("read failed after " + r.secret)
}

func TestReadSetupTokenErrorsCarryNoReaderBytes(t *testing.T) {
	t.Parallel()
	_, err := readSetupToken(leakingReader{secret: authAddTestToken}, io.Discard)
	if err == nil || err.Error() != "read setup token from standard input" {
		t.Fatalf("read error = %v, want the fixed refusal", err)
	}
}

func TestAuthListNamesTheEffectivePoolOfAnIdentityWithoutItsOwn(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	identity := domain.AuthIdentity{ID: "claude-poolless", Provider: "claude", Enabled: true, CostOwner: "operator"}
	st := storetest.Open(t, dbPath, store.Options{})
	if err := st.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(context.Background(), identity, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	listed := runAuthListForTest(t, dbPath).Identities
	if len(listed) != 1 || listed[0].UsagePool == "" || listed[0].UsagePool != identity.EffectiveUsagePool() ||
		listed[0].MaxParallelExecutions == 0 {
		t.Fatalf("listed = %+v, want the effective pool %q with its limits", listed, identity.EffectiveUsagePool())
	}
}
