package cordon

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func codexAccessSnapshot(t *testing.T) (runnerio.CodexAccessSnapshot, []byte) {
	t.Helper()
	payload := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(4*time.Hour).Unix()))
	body := fmt.Appendf(nil,
		`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":"h.%s.s","refresh_token":""}}`,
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
		Instructions: []byte("# Review instructions\n"), Args: []string{"exec", "--json"},
		Credential: snapshot, Checkout: &fakeSeeder{},
	}
}

func TestCodexReviewStagesItsCredentialForTheRunAloneAndRemovesItAtTheEnd(t *testing.T) {
	t.Parallel()
	cfg := codexConfig(t)
	const id = "run-codex-review"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		req := codexReviewRequest(t, id)
		credential := req.Credential.Reveal()
		var staged, stdin []byte
		var mode os.FileMode
		launcher := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			staged, _ = os.ReadFile(filepath.Join(l.codexHome, "auth.json"))
			if info, err := os.Stat(l.codexAuth); err == nil {
				mode = info.Mode().Perm()
			}
			stdin, _ = io.ReadAll(spec.stdin)
			_, _ = io.WriteString(spec.stdout, "{\"type\":\"turn.completed\"}\n")
			p.exit(0)
		}}
		b := fakeBackend(t, cfg, launcher)
		got, err := b.CodexReview(t.Context(), req)
		if err != nil {
			t.Fatalf("CodexReview: %v", err)
		}
		if got.EndedBy != EndedByExited || got.ExitCode != 0 {
			t.Fatalf("CodexReview = %+v", got)
		}
		if !bytes.Equal(staged, credential) || mode != 0o400 {
			t.Fatalf("the run read %d bytes of mode %s through CODEX_HOME, want the access-only snapshot at 0400", len(staged), mode)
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
		Version: requestVersion, RunID: id, Kind: kindCodexReview,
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
