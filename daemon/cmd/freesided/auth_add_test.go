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

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

const authAddTestToken = "sk-ant-" + "oat01-command-fixture-0123456789abcdef"

// unavailableRuntime lists no volumes and then fails the volume create, the
// first mutating call Claude enrollment makes; any other method would panic
// on the nil embedded interface, proving the command went no further.
type unavailableRuntime struct{ ward.Runtime }

func (unavailableRuntime) ListVolumes(context.Context) ([]ward.VolumeSummary, error) {
	return nil, nil
}

func (unavailableRuntime) CreateVolume(context.Context, string, int64, []ward.Label) error {
	return errors.New("runtime unavailable")
}

// unavailableAttachedRuntime is unavailableRuntime for the Antigravity
// guests; it starts nothing, and enrollment fails before it would.
type unavailableAttachedRuntime struct{ unavailableRuntime }

func (unavailableAttachedRuntime) StartAttached(context.Context, string, io.Reader, io.Writer, io.Writer) (int, error) {
	return 0, errors.New("runtime unavailable")
}

// fakeTerminal stands in for the operator's terminal and counts restores.
type fakeTerminal struct{ restored int }

func (f *fakeTerminal) claim(stdin io.Reader, stdout, stderr io.Writer) (ward.AntigravityTerminal, func() error, error) {
	return ward.AntigravityTerminal{Stdin: stdin, Stdout: stdout, Stderr: stderr},
		func() error { f.restored++; return nil }, nil
}

func noTerminal(io.Reader, io.Writer, io.Writer) (ward.AntigravityTerminal, func() error, error) {
	return ward.AntigravityTerminal{}, nil, errAntigravityNeedsTerminal
}

func authAddTestDeps() authAddDeps {
	return authAddDeps{
		codexRefresher:  &commandCodexAuthRefresher{},
		runtime:         func(string) ward.Runtime { return unavailableRuntime{} },
		attachedRuntime: func(string) ward.AttachedRuntime { return unavailableAttachedRuntime{} },
		terminal:        (&fakeTerminal{}).claim,
	}
}

func antigravityAuthAddArgs(dbPath string) []string {
	return []string{
		"-db", dbPath, "-client", "antigravity_cli", "-auth-identity", "google-main",
		"-route", "google-antigravity", "-cost-owner", "operator",
		"-account", "acct-fixture-0003", "-home-volume", "freeside-google-main-home",
		"-agent-image", "example.test/agy@sha256:" + strings.Repeat("2", 64),
		"-approve-calls", "review",
	}
}

func claudeAuthAddArgs(dbPath string) []string {
	return []string{
		"-db", dbPath, "-client", "claude_code", "-auth-identity", "claude-main",
		"-route", "anthropic-subscription", "-cost-owner", "operator",
		"-account", "acct-fixture-0002", "-auth-volume", "freeside-claude-main-auth",
		"-exporter-image", "example.test/exporter@sha256:" + strings.Repeat("0", 64),
		"-agent-image", "example.test/agent-claude@sha256:" + strings.Repeat("1", 64),
	}
}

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
	var result ward.CodexAuthEnrollmentResult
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

// writeCodexLoginWithAccount writes an operator Codex login whose tokens name
// the account an enrollment binds.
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

// TestAuthAddAdoptsTheStoreEnrollCodexEnrolled proves auth add on an identity
// enroll-codex first enrolled records the client enrollment over the live
// store as it stands: it spends no login, writes no store byte, and leaves no
// hold, even given the login enroll-codex already spent. A rerun reuses the
// enrollment and records nothing.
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
	// enroll-codex records the store path resolved, and TempDir's may not be.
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
		var result ward.CodexAuthEnrollmentResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatalf("decode %q: %v", stdout.String(), err)
		}
		if result.EnrollmentID != "codex-primary/codex_cli" || result.AuthStorePath != wantStorePath ||
			result.AuthStoreDigest != liveDigest || result.AttentionItemID != "" {
			t.Fatalf("auth add (%s) result = %+v", verb, result)
		}
		if note := stderr.String(); !strings.Contains(note, verb) ||
			!strings.Contains(note, "did not use the login at -input-file") {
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
	adapters, err := wardstore.New(st)
	if err != nil {
		t.Fatal(err)
	}
	_, generation, found, err := adapters.Adoption.Enrolled(ctx, "codex-primary", domain.HarnessClientCodexCLI)
	if err != nil || !found || *generation.StoreManifestDigest != liveDigest {
		t.Fatalf("enrolled generation = %+v, %t, %v; want the live store's digest", generation, found, err)
	}
	if needs, err := adapters.AuthState.NeedsCodexAuthReenrollment(ctx, "codex-primary"); err != nil || needs {
		t.Fatalf("hold after auth add = %t, %v", needs, err)
	}
}

// TestAuthAddClaudeFailureLeavesARetryableEnrollment drives the command up
// to the runtime: the identity and enrollment are recorded, no generation
// is, and neither output stream nor the error carries the token.
func TestAuthAddClaudeFailureLeavesARetryableEnrollment(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	var stdout, stderr bytes.Buffer
	seedTemplateStore(t, dbPath)
	err := runAuthAddCommand(context.Background(), claudeAuthAddArgs(dbPath),
		strings.NewReader(authAddTestToken+"\n"), &stdout, &stderr, authAddTestDeps())
	if err == nil || !strings.Contains(err.Error(), "runtime unavailable") {
		t.Fatalf("auth add = %v, want the runtime failure", err)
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

// A failed Antigravity enrollment leaves the identity and an enrollment with
// no generation, which auth list shows with its masked label, and the
// operator's terminal is restored.
func TestAuthAddAntigravityFailureLeavesARetryableEnrollment(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	deps := authAddTestDeps()
	terminal := &fakeTerminal{}
	deps.terminal = terminal.claim
	var stderr bytes.Buffer
	err := runAuthAddCommand(context.Background(), antigravityAuthAddArgs(dbPath), strings.NewReader(""),
		io.Discard, &stderr, deps)
	if err == nil || !strings.Contains(err.Error(), "runtime unavailable") {
		t.Fatalf("auth add = %v, want the runtime failure", err)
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

// Without a terminal the command refuses before it opens the store.
func TestAuthAddAntigravityRequiresATerminal(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	deps := authAddTestDeps()
	deps.terminal = noTerminal
	err := runAuthAddCommand(context.Background(), antigravityAuthAddArgs(dbPath), strings.NewReader(""),
		io.Discard, io.Discard, deps)
	if !errors.Is(err, errAntigravityNeedsTerminal) {
		t.Fatalf("auth add = %v, want %v", err, errAntigravityNeedsTerminal)
	}
	if _, statErr := os.Stat(dbPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("refused run still created the store: %v", statErr)
	}
}

func TestAuthAddClaudeRefusesABadTokenBeforeTouchingTheStore(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	apiKey := "sk-ant-api03-" + strings.Repeat("k", 40)
	err := runAuthAddCommand(context.Background(), claudeAuthAddArgs(dbPath),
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
		return append(append([]string{}, args[:i]...), args[i+2:]...)
	}
	claude := claudeAuthAddArgs(dbPath)
	antigravity := antigravityAuthAddArgs(dbPath)
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no client":            {without(claude, "-client"), "-client is required"},
		"unknown client":       {append(without(claude, "-client"), "-client", "gemini"), `"gemini" is not`},
		"antigravity account":  {without(antigravity, "-account"), "-account is required"},
		"antigravity home":     {without(antigravity, "-home-volume"), "-home-volume is required"},
		"antigravity agent":    {without(antigravity, "-agent-image"), "-agent-image is required"},
		"antigravity approval": {without(antigravity, "-approve-calls"), "-approve-calls is required"},
		"antigravity writer kind": {
			append(without(antigravity, "-approve-calls"), "-approve-calls", "review,writer"),
			"unknown Antigravity call kind",
		},
		"claude approval": {append(claude, "-approve-calls", "review"), "applies only to antigravity_cli"},
		"no route":        {without(claude, "-route"), "-route is required"},
		"claude account":  {without(claude, "-account"), "-account is required"},
		"claude volume":   {without(claude, "-auth-volume"), "-auth-volume is required"},
		"claude agent":    {without(claude, "-agent-image"), "-agent-image is required"},
		"tag-only claude agent": {
			append(without(claude, "-agent-image"), "-agent-image", "example.test/agent-claude:latest"),
			"-agent-image must be digest-pinned",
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
		"oversize":  "sk-ant-oat01-" + strings.Repeat("z", ward.MaxSetupTokenBytes+8),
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

// TestParseAntigravityCallApproval pins the -approve-calls answers auth add
// and auth re-enroll share: none approves nothing, a list approves its
// kinds, and none can't join a list.
func TestParseAntigravityCallApproval(t *testing.T) {
	t.Parallel()
	for value, want := range map[string][]domain.AntigravityCallKind{
		"none":                {},
		"review,proof_launch": {domain.AntigravityCallReview, domain.AntigravityCallProofLaunch},
	} {
		if got, err := parseAntigravityCallApproval(value); err != nil || !slices.Equal(got, want) {
			t.Errorf("parse(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
	if _, err := parseAntigravityCallApproval("none,review"); err == nil ||
		!strings.Contains(err.Error(), "none can't be listed with a kind") {
		t.Errorf("parse(none,review) = %v, want the none-with-a-kind refusal", err)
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
	err = runAuthAddCommand(context.Background(), claudeAuthAddArgs(dbPath),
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
