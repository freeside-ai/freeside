//go:build darwin && cgo

package cordon_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const (
	testBuild = "contract-test-build"
	serveVerb = "cordonhost-serve"
)

func init() { cordon.RegisterTestVerb(serveVerb, serveForTest) }

type seam interface {
	Launch(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error)
	Check(context.Context, cordon.CheckRequest) (cordon.CheckResult, error)
	Recover(context.Context, cordon.RecoverRequest) (cordon.RecoveryResult, error)
	Export(context.Context, cordon.ExportRequest) (cordon.ExportResult, error)
	AuthenticateReleasedExport(ctx context.Context, runID, dir string, writer *runnerio.ACPWriterLaunch) error
	RecoverCheck(context.Context, cordon.CheckRecoverRequest) (cordon.CheckResult, error)
	SendMessage(ctx context.Context, runID string, ordinal int64, commandID, text string) error
	ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error)
	Detach()
}

type opener func(t *testing.T, cfg cordon.Config, seeder cordon.Seeder) func() seam

func inProcess(t *testing.T, cfg cordon.Config, seeder cordon.Seeder) func() seam {
	return func() seam {
		b, err := cordon.New(cfg, seeder)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
}

func served(t *testing.T, cfg cordon.Config, seeder cordon.Seeder) func() seam {
	h := newServedHost(t, cfg, seeder)
	return func() seam { return h.client(t, &records{}) }
}

func TestTheSeamsKeepOneContract(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]opener{"in process": inProcess, "served": served} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("clean exit", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				got, err := open(t, cfg, moduleSeeder{})().Launch(t.Context(), cordon.HostRequest("clean", "", "spawn", "exit"))
				if err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got.EndedBy != cordon.EndedByExited || got.ExitCode != 0 {
					t.Fatalf("Launch = %+v, want a clean exit", got)
				}
				requireSurvivorsDead(t, cfg, "clean")
			})
			t.Run("failed exit", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				got, err := open(t, cfg, moduleSeeder{})().Launch(t.Context(), cordon.HostRequest("failed", "", "exit", "3", "the", "failure"))
				if err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got.EndedBy != cordon.EndedByExited || got.ExitCode != 3 {
					t.Fatalf("Launch = %+v, want exit 3", got)
				}
				requireTranscript(t, got.TranscriptPath, "the failure\n")
			})
			t.Run("input files", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				bodies := map[string]string{"task/notes.txt": "the operator's notes", "discussion/3/1.png": "a stand-in for an image"}
				const dir = "$" + cordon.InputFilesVariable + "/"
				req := cordon.WithInputs(cordon.HostRequest("inputs", strings.Join([]string{
					"allow\tread-is\t" + dir + "task/notes.txt\t" + bodies["task/notes.txt"] + "\n",
					"allow\tread-is\t" + dir + "discussion/3/1.png\t" + bodies["discussion/3/1.png"] + "\n",
					"deny\twrite\t" + dir + "task/notes.txt\n",
				}, ""), "probe"), bodies, "task/notes.txt", "discussion/3/1.png")
				got, err := open(t, cfg, moduleSeeder{})().Launch(t.Context(), req)
				if err != nil {
					t.Fatalf("Launch: %v", err)
				}
				transcript, err := os.ReadFile(cordon.Transcript(cfg, "inputs"))
				if err != nil {
					t.Fatal(err)
				}
				if got.ExitCode != 0 || strings.Count(string(transcript), "ok ") != 3 {
					t.Fatalf("exit %d, want every probe ok:\n%s", got.ExitCode, transcript)
				}
			})
			t.Run("input bytes that do not match", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				req := cordon.WithInputServedAs(cordon.HostRequest("mismatch", "", "exit", "0"), "task/notes.txt", "notes", "n0tes")
				if _, err := open(t, cfg, moduleSeeder{})().Launch(t.Context(), req); !errors.Is(err, cordon.ErrInputMismatch) {
					t.Fatalf("Launch = %v, want %v", err, cordon.ErrInputMismatch)
				}
				if _, err := os.Lstat(cordon.Worktree(cfg, "mismatch")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the refused launch was seeded: %v", err)
				}
			})
			t.Run("live transcript", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				launcher := open(t, cfg, moduleSeeder{})()
				launched := make(chan error, 1)
				go func() {
					_, err := launcher.Launch(t.Context(), cordon.HostRequest("live", "", "spawn", "release"))
					launched <- err
				}()
				startedAgent(t, cfg, "live")
				deadline := time.Now().Add(30 * time.Second)
				var got []byte
				for len(got) < len("working\nworking\n") && time.Now().Before(deadline) {
					var err error
					if got, err = launcher.ReadLiveTranscript(t.Context(), "live", 0, 1<<20); err != nil {
						t.Fatalf("ReadLiveTranscript of a running writer: %v", err)
					}
					time.Sleep(50 * time.Millisecond)
				}
				if !strings.HasPrefix(string(got), "working\nworking\n") {
					t.Fatalf("the running writer's transcript = %q", got)
				}
				if part, err := launcher.ReadLiveTranscript(t.Context(), "live", 8, 4); err != nil || string(part) != "work" {
					t.Fatalf("ReadLiveTranscript(8, 4) = %q, %v", part, err)
				}
				if _, err := launcher.ReadLiveTranscript(t.Context(), "nowhere", 0, 1); !errors.Is(err, cordon.ErrNoRun) {
					t.Fatalf("a run with no directory = %v, want ErrNoRun", err)
				}
				if err := os.WriteFile(filepath.Join(cordon.Worktree(cfg, "live"), "release"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := <-launched; err != nil {
					t.Fatalf("Launch: %v", err)
				}
				requireSurvivorsDead(t, cfg, "live")
			})
			t.Run("cancellation", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				launcher := open(t, cfg, moduleSeeder{})()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go func() {
					awaitFile(t, filepath.Join(cordon.Worktree(cfg, "canceled"), "pids"))
					cancel()
				}()
				got, err := launcher.Launch(ctx, cordon.HostRequest("canceled", "", "spawn", "chatter"))
				if err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got.EndedBy != cordon.EndedByCanceled {
					t.Fatalf("Launch = %+v, want canceled", got)
				}
				requireSurvivorsDead(t, cfg, "canceled")
			})
			t.Run("stall", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				cfg.StallLimit = 2 * time.Second
				got, err := open(t, cfg, moduleSeeder{})().Launch(t.Context(), cordon.HostRequest("stalled", "", "spawn", "silent"))
				if err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got.EndedBy != cordon.EndedByStalled {
					t.Fatalf("Launch = %+v, want stalled", got)
				}
				requireSurvivorsDead(t, cfg, "stalled")
			})
			t.Run("recovery after detach", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				seams := open(t, cfg, moduleSeeder{})
				first := seams()
				launched := make(chan error, 1)
				go func() {
					_, err := first.Launch(t.Context(), cordon.HostRequest("detached", "", "spawn", "release", "3"))
					launched <- err
				}()
				agent := startedAgent(t, cfg, "detached")
				first.Detach()
				if err := <-launched; !errors.Is(err, cordon.ErrDetached) {
					t.Fatalf("Launch after Detach = %v, want ErrDetached", err)
				}
				if !cordon.ProcessLive(t, agent) {
					t.Fatal("the agent died with the detach")
				}
				got := recoverReleased(t, seams(), cfg, "detached")
				requireFailedRecovery(t, got)
				requireSurvivorsDead(t, cfg, "detached")
			})
			t.Run("clean exit exports", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				base, baseSHA := gitBase(t)
				s := open(t, cfg, cordon.GitSeeder(base))()
				req := cordon.HostRequest("exported", "", "write", "result.json", `{"type":"result"}`)
				req.BaseSHA = baseSHA
				if got, err := s.Launch(t.Context(), req); err != nil || got.ExitCode != 0 {
					t.Fatalf("Launch = %+v, %v", got, err)
				}
				res, err := s.Export(t.Context(), cordon.ExportRequestFor("exported"))
				if err != nil {
					t.Fatalf("Export: %v", err)
				}
				if res.BaseSHA != baseSHA {
					t.Fatalf("exported from %s, want %s", res.BaseSHA, baseSHA)
				}
				if err := s.AuthenticateReleasedExport(t.Context(), "exported", res.Dir, nil); err != nil {
					t.Fatalf("AuthenticateReleasedExport: %v", err)
				}
				want := importedTree(t, base, cordon.ExportDir(cfg, "exported"), baseSHA)
				if got := importedTree(t, base, res.Dir, baseSHA); got != want {
					t.Fatalf("imported tree %s, want the in-process export's %s", got, want)
				}
			})
			t.Run("recovery after detach exports", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				seams := open(t, cfg, moduleSeeder{})
				first := seams()
				launched := make(chan error, 1)
				go func() {
					_, err := first.Launch(t.Context(), cordon.HostRequest("detached", "", "spawn", "release", "0"))
					launched <- err
				}()
				startedAgent(t, cfg, "detached")
				first.Detach()
				if err := <-launched; !errors.Is(err, cordon.ErrDetached) {
					t.Fatalf("Launch after Detach = %v, want ErrDetached", err)
				}
				s := seams()
				got := recoverReleased(t, s, cfg, "detached")
				if got.Outcome != cordon.RecoveryExported || got.EndedBy != cordon.EndedByExited || got.Export.Dir == "" {
					t.Fatalf("Recover = %+v, want an export", got)
				}
				if err := s.AuthenticateReleasedExport(t.Context(), "detached", got.Export.Dir, nil); err != nil {
					t.Fatalf("AuthenticateReleasedExport: %v", err)
				}
				requireSurvivorsDead(t, cfg, "detached")
			})
			t.Run("message", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				seams := open(t, cfg, moduleSeeder{})
				first := seams()
				type outcome struct {
					got cordon.LaunchResult
					err error
				}
				done := make(chan outcome, 1)
				go func() {
					got, err := first.Launch(t.Context(), cordon.HostRequest("steer", "the prompt", "steer"))
					done <- outcome{got, err}
				}()
				awaitContent(t, cordon.Transcript(cfg, "steer"), `got "the prompt"`)
				for _, s := range []seam{first, seams()} {
					if err := s.SendMessage(t.Context(), "steer", 1, "cmd-1", "keep going"); err != nil {
						t.Fatalf("SendMessage 1: %v", err)
					}
				}
				if err := first.SendMessage(t.Context(), "steer", 2, "cmd-2", "end turn"); err != nil {
					t.Fatalf("SendMessage 2: %v", err)
				}
				r := <-done
				if r.err != nil || r.got.EndedBy != cordon.EndedByExited || r.got.ExitCode != 0 {
					t.Fatalf("Launch = %+v, %v; want a clean exit", r.got, r.err)
				}
				transcript, err := os.ReadFile(cordon.Transcript(cfg, "steer"))
				if err != nil {
					t.Fatal(err)
				}
				want := "got \"the prompt\"\ngot \"keep going\"\ngot \"end turn\"\n" +
					`{"subtype":"success","type":"result","is_error":false}` + "\neof\n"
				if string(transcript) != want {
					t.Fatalf("transcript = %q, want %q", transcript, want)
				}
				if err := first.SendMessage(t.Context(), "steer", 3, "cmd-3", "too late"); !errors.Is(err, cordon.ErrRunEnded) {
					t.Fatalf("SendMessage after the end = %v, want ErrRunEnded", err)
				}
			})
			t.Run("check output", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				got, err := open(t, cfg, moduleSeeder{})().Check(t.Context(), cordon.HostCheck(cfg, "check-failed", "exit", "3", "the", "failure"))
				if err != nil {
					t.Fatalf("Check: %v", err)
				}
				if got.EndedBy != cordon.EndedByExited || got.ExitCode != 3 || string(got.Output) != "the failure\n" {
					t.Fatalf("Check = %+v, want exit 3 with its output", got)
				}
			})
			t.Run("check cancellation", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				checker := open(t, cfg, moduleSeeder{})()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go func() {
					awaitFile(t, filepath.Join(cordon.Worktree(cfg, "check-canceled"), "pids"))
					cancel()
				}()
				got, err := checker.Check(ctx, cordon.HostCheck(cfg, "check-canceled", "spawn", "chatter"))
				if err != nil {
					t.Fatalf("Check: %v", err)
				}
				if got.EndedBy != cordon.EndedByCanceled {
					t.Fatalf("Check = %+v, want canceled", got)
				}
				requireSurvivorsDead(t, cfg, "check-canceled")
			})
			t.Run("check recovery after detach", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				seams := open(t, cfg, moduleSeeder{})
				first := seams()
				checked := make(chan error, 1)
				go func() {
					_, err := first.Check(t.Context(), cordon.HostCheck(cfg, "check-detached", "spawn", "release", "3"))
					checked <- err
				}()
				command := startedAgent(t, cfg, "check-detached")
				first.Detach()
				if err := <-checked; !errors.Is(err, cordon.ErrDetached) {
					t.Fatalf("Check after Detach = %v, want ErrDetached", err)
				}
				if !cordon.ProcessLive(t, command) {
					t.Fatal("the command died with the detach")
				}
				got := recoverReleasedCheck(t, seams(), cfg, "check-detached")
				if got.EndedBy != cordon.EndedByExited || got.ExitCode != 3 || !bytes.Contains(got.Output, []byte("working\n")) {
					t.Fatalf("RecoverCheck = %+v, want exit 3 with the run's output", got)
				}
				requireSurvivorsDead(t, cfg, "check-detached")
			})
			t.Run("recover check of no run", func(t *testing.T) {
				t.Parallel()
				cfg := cordon.HostConfig(t)
				_, err := open(t, cfg, moduleSeeder{})().RecoverCheck(t.Context(), cordon.CheckRecoverRequest{RunID: "never", MaxOutputBytes: 1 << 10})
				if !errors.Is(err, cordon.ErrNoRun) {
					t.Fatalf("RecoverCheck = %v, want ErrNoRun", err)
				}
			})
		})
	}
}

func TestAServedExportWaitsForTheEndAndLastsUntilRelease(t *testing.T) {
	t.Parallel()
	cfg := cordon.HostConfig(t)
	h := newServedHost(t, cfg, moduleSeeder{})
	client := h.client(t, &records{})
	launched := make(chan error, 1)
	go func() {
		got, err := client.Launch(t.Context(), cordon.HostRequest("running", "", "spawn", "release", "0"))
		if err == nil && got.ExitCode != 0 {
			err = fmt.Errorf("exit %d", got.ExitCode)
		}
		launched <- err
	}()
	startedAgent(t, cfg, "running")
	for _, runID := range []string{"running", "never"} {
		if _, err := client.Export(t.Context(), cordon.ExportRequestFor(runID)); !errors.Is(err, cordon.ErrNoEndRecord) {
			t.Fatalf("exporting %s = %v, want ErrNoEndRecord", runID, err)
		}
		if _, err := os.Lstat(cordon.ExportDir(cfg, runID)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a refused export of %s wrote one: %v", runID, err)
		}
	}
	if entries, err := os.ReadDir(h.exports); err != nil || len(entries) != 0 {
		t.Fatalf("refused exports left %v, %v", entries, err)
	}
	if err := os.WriteFile(filepath.Join(cordon.Worktree(cfg, "running"), "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-launched; err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if _, err := client.Export(t.Context(), cordon.ExportRequestFor("running")); err != nil {
		t.Fatalf("Export: %v", err)
	}
	receipt := filepath.Join(h.exports, "running")
	for _, dir := range []string{cordon.RunDir(cfg, "running"), receipt} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("before release: %v", err)
		}
	}
	if err := client.ReleaseFinished(t.Context(), []string{"running"}); err != nil {
		t.Fatalf("ReleaseFinished: %v", err)
	}
	for _, dir := range []string{cordon.RunDir(cfg, "running"), receipt} {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("after release %s: %v", dir, err)
		}
	}
}

func gitBase(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	cordon.Git(t, base, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(base, "README"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cordon.Git(t, base, "add", "README")
	cordon.Git(t, base, "commit", "-q", "-m", "base")
	return base, cordon.Git(t, base, "rev-parse", "HEAD")
}

func importedTree(t *testing.T, base, dir, baseSHA string) string {
	t.Helper()
	checkout := filepath.Join(t.TempDir(), "checkout")
	cordon.Git(t, "", "clone", "-q", base, checkout)
	got, err := importer.Import(t.Context(), dir, checkout, importer.Options{BaseSHA: baseSHA, CommitDate: time.Unix(1_700_000_000, 0)})
	if err != nil {
		t.Fatalf("Import %s: %v", dir, err)
	}
	if len(got.Changes) == 0 {
		t.Fatalf("Import %s changed nothing", dir)
	}
	return cordon.Git(t, checkout, "rev-parse", got.CommitSHA+"^{tree}")
}

func TestAServedLaunchSeedsTheExactBaseAndCarriesNoToken(t *testing.T) {
	t.Parallel()
	cfg := cordon.HostConfig(t)
	base := t.TempDir()
	cordon.Git(t, base, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(base, "file"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cordon.Git(t, base, "add", "file")
	cordon.Git(t, base, "commit", "-q", "-m", "base")
	baseSHA := cordon.Git(t, base, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(base, "file"), []byte("later\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cordon.Git(t, base, "commit", "-q", "-am", "later")

	h := newServedHost(t, cfg, cordon.GitSeeder(base))
	client := h.client(t, &records{})
	req := cordon.HostRequest("witness", "the prompt", "witness")
	req.BaseSHA = baseSHA
	got, err := client.Launch(t.Context(), req)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	transcript, err := os.ReadFile(cordon.Transcript(cfg, "witness"))
	if err != nil {
		t.Fatal(err)
	}
	if got.ExitCode != 0 {
		t.Fatalf("exit %d:\n%s", got.ExitCode, transcript)
	}
	token := []byte(cordon.FixtureToken)
	if want := fmt.Sprintf("token %d %x\n", len(token), sha256.Sum256(token)); !bytes.Contains(transcript, []byte(want)) {
		t.Fatalf("the agent did not read the token on its descriptor:\n%s", transcript)
	}
	if !bytes.Contains(transcript, []byte("arg "+cordon.FixtureAgentArg+"\n")) || !bytes.Contains(transcript, []byte("env HOME=")) {
		t.Fatalf("the transcript lacks the agent's argv or environment:\n%s", transcript)
	}
	if at := bytes.Index(transcript, token); at >= 0 {
		t.Fatalf("the agent's argv or environment holds the token at offset %d", at)
	}
	if head := cordon.Git(t, cordon.Worktree(cfg, "witness"), "rev-parse", "HEAD"); head != baseSHA {
		t.Fatalf("the run starts at %s, want the base %s", head, baseSHA)
	}
	for _, dir := range []string{cfg.RunsRoot, h.seedRoot, h.scratch} {
		requireNoToken(t, dir, token)
	}
	if at := bytes.Index([]byte(h.log.String()), token); at >= 0 {
		t.Fatalf("the launcher's log holds the token at offset %d", at)
	}
	if h.ownSeeds.calls.Load() != 0 {
		t.Fatal("the serving backend's own seeder was called")
	}
}

func TestAServedRefusalIsTheBackendsTypedFailure(t *testing.T) {
	t.Parallel()
	cfg := cordon.PinnedConfig(t)
	facts := cordon.HostFacts{Accessibility: true, DesktopSession: true, Console: true}
	h := newServedHost(t, cfg, moduleSeeder{}, func(b *cordon.Backend) {
		cordon.WithHostFacts(b, facts)
	})
	client := h.client(t, &records{})
	hello, err := client.Hello(t.Context())
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.Facts == nil || *hello.Facts != facts {
		t.Fatalf("the hello's facts = %+v, want %+v", hello.Facts, facts)
	}
	_, err = client.Launch(t.Context(), cordon.HostRequest("refused", "", "exit", "0"))
	requireApprovalRefusal(t, "Launch", err)
	_, err = client.Check(t.Context(), cordon.HostCheck(cfg, "refused-check", "exit", "0"))
	requireApprovalRefusal(t, "Check", err)
	for _, id := range []string{"refused", "refused-check"} {
		if _, err := os.Stat(cordon.Worktree(cfg, id)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a refused launch claimed %s's directory: %v", id, err)
		}
	}
	requireApprovalRefusal(t, "Full", client.Suite(domain.BackendCordonedHostProcess).Full(t.Context()))
}

func requireApprovalRefusal(t *testing.T, op string, err error) {
	t.Helper()
	var failure *cordon.ConformanceFailure
	if !errors.As(err, &failure) || failure.Check != cordon.CheckApprovals || !strings.Contains(failure.Reason, "accessibility") {
		t.Fatalf("%s = %v, want the %q failure naming accessibility", op, err, cordon.CheckApprovals)
	}
}

func TestAServedPassRecordsBoundToTheHello(t *testing.T) {
	t.Parallel()
	cfg := cordon.SuiteConfig(t)
	h := newServedHost(t, cfg, moduleSeeder{})
	rec := &records{}
	client := h.client(t, rec)
	hello, err := client.Hello(t.Context())
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if err := client.Suite(domain.BackendCordonedHostProcess).Full(t.Context()); err != nil {
		t.Fatalf("Full: %v", err)
	}
	kept := rec.kept()
	var outcomes []domain.ConformanceOutcome
	for _, r := range kept {
		outcomes = append(outcomes, r.Outcome)
		if r.ConfigurationDigest != hello.ConfigurationDigest(domain.BackendCordonedHostProcess) {
			t.Errorf("a %s record names digest %s, want the hello's %s", r.Outcome, r.ConfigurationDigest, hello.ConfigurationDigest(domain.BackendCordonedHostProcess))
		}
	}
	if want := []domain.ConformanceOutcome{domain.ConformanceSuperseded, domain.ConformancePassed}; !slices.Equal(outcomes, want) {
		t.Fatalf("recorded %v, want %v", outcomes, want)
	}
	if !declares(h.backend) {
		t.Fatal("a recorded pass does not declare the class on the launcher")
	}
	rec.fail(errors.New("the store is full"))
	if err := client.Suite(domain.BackendCordonedHostProcess).Full(t.Context()); !errors.Is(err, cordon.ErrConformanceRecord) {
		t.Fatalf("Full with a failing recorder = %v, want ErrConformanceRecord", err)
	}
	if declares(h.backend) {
		t.Fatal("a pass whose record was not kept left the class declared")
	}
}

func TestServedClaudePinSurvivesVendorCleanupButProofEndsAtRestart(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"standalone", "bundle"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			base := cordon.SuiteConfig(t)
			source := filepath.Join(base.Home, "vendor", "claude")
			if layout == "bundle" {
				contents := filepath.Join(base.Home, "vendor", "claude.app", "Contents")
				source = filepath.Join(contents, "MacOS", "claude")
				for _, name := range []string{"Info.plist", "_CodeSignature/CodeResources"} {
					path := filepath.Join(contents, name)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("signed"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			approved, err := os.ReadFile(base.AgentCLI)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(source), 0o700); err != nil {
				t.Fatal(err)
			}
			execfixture.Write(t, source, approved, 0o700)
			base.AgentCLI = source
			start := func() (cordon.Config, *cordonhost.Client, *cordon.Backend) {
				t.Helper()
				cfg, err := launcherFromSettings(base)
				if err != nil {
					t.Fatal(err)
				}
				if err := cfg.RetainLauncherClaude(); err != nil {
					t.Fatal(err)
				}
				h := newServedHost(t, cfg, moduleSeeder{})
				return cfg, h.client(t, &records{}), h.backend
			}
			const class = domain.BackendCordonedHostProcess
			cfg, client, backend := start()
			launch := func(client *cordonhost.Client, id string) error {
				t.Helper()
				req := cordon.HostRequest(id, "", "exit", "0", "approved", "bytes")
				req.RequireProof = true
				got, err := client.Launch(t.Context(), req)
				if err == nil {
					if got.ExitCode != 0 || got.EndedBy != cordon.EndedByExited {
						t.Fatalf("launch %s: %+v", id, got)
					}
					requireTranscript(t, cordon.Transcript(cfg, id), "approved bytes\n")
				}
				return err
			}
			if err := client.Suite(class).Full(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := launch(client, "before"); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(source); err != nil {
				t.Fatal(err)
			}
			if err := launch(client, "gone"); err != nil {
				t.Fatal(err)
			}
			execfixture.Write(t, source, []byte("#!/bin/sh\necho unapproved\n"), 0o700)
			if err := launch(client, "replaced"); err != nil {
				t.Fatal(err)
			}
			again, restarted, fresh := start()
			if cfg.AgentCLI != again.AgentCLI || backend.ConfigurationDigest() != fresh.ConfigurationDigest() {
				t.Fatal("vendor cleanup changed the retained pin or the served digest")
			}
			if err := launch(restarted, "unproved"); err == nil || !strings.Contains(err.Error(), cordon.CheckDeclaration) {
				t.Fatalf("launch before a fresh pass: %v", err)
			}
			if err := restarted.Suite(class).Full(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := launch(restarted, "restarted"); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(cfg.AgentCLI); err != nil {
				t.Fatal(err)
			}
			if err := restarted.Suite(class).ProbeBeforeJob(t.Context()); err == nil || !strings.Contains(err.Error(), source) ||
				!strings.Contains(err.Error(), cfg.AgentCLISHA256) || strings.Contains(err.Error(), "refresh-cordon") || declares(fresh) {
				t.Fatalf("missing pin failed to withdraw proof with exact restore instructions: %v", err)
			}
			if err := launch(client, "refused"); err == nil || !strings.Contains(err.Error(), cordon.CheckAgentCLIPin) {
				t.Fatalf("launch with neither copy: %v", err)
			}
			if _, err := os.Stat(cordon.RunDir(cfg, "refused")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("claimed a run before refusing the pin: %v", err)
			}
		})
	}
}

func TestAKilledLauncherLeavesItsRunForTheNext(t *testing.T) {
	t.Parallel()
	base := cordon.SuiteConfig(t)
	approved, err := os.ReadFile(base.AgentCLI)
	if err != nil {
		t.Fatal(err)
	}
	base.AgentCLI = filepath.Join(base.Home, "vendor")
	execfixture.Write(t, base.AgentCLI, approved, 0o700)
	cfg, err := launcherFromSettings(base)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(shortDir(t), "l.sock")
	seedRoot := filepath.Join(t.TempDir(), "seeds")
	launcher := startLauncher(t, cfgPath, socket, seedRoot)
	first := newClient(t, socket, moduleSeeder{}, &records{})
	launched := make(chan error, 1)
	go func() {
		_, err := first.Launch(t.Context(), cordon.HostRequest("restart", "", "spawn", "release", "3"))
		launched <- err
	}()
	agent := startedAgent(t, cfg, "restart")
	_ = launcher.Process.Kill()
	_ = launcher.Wait()
	if err := <-launched; !errors.Is(err, cordon.ErrDetached) {
		t.Fatalf("Launch across the kill = %v, want ErrDetached", err)
	}
	if !cordon.ProcessLive(t, agent) {
		t.Fatal("the agent died with its launcher")
	}
	for _, path := range []string{base.AgentCLI, cfg.AgentCLI} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	startLauncher(t, cfgPath, socket, seedRoot)
	if held, err := cordonhost.Holds(t.Context(), socket, testBuild); err != nil || !slices.Contains(held, "restart") {
		t.Fatalf("holds with no verified pin = %v, %v", held, err)
	}
	got := recoverReleased(t, newClient(t, socket, moduleSeeder{}, &records{}), cfg, "restart")
	requireFailedRecovery(t, got)
	requireSurvivorsDead(t, cfg, "restart")
}

func launcherFromSettings(base cordon.Config) (cordon.Config, error) {
	cfg, err := cordon.NewLauncherConfig(cordon.BackendConfig{
		AgentCLI: base.AgentCLI, AgentCLISHA256: base.AgentCLISHA256, Projects: base.Projects, ProtectedRoots: base.ProtectedRoots,
		StallLimit: base.StallLimit, EndGrace: base.EndGrace, EndProofTimeout: base.EndProofTimeout,
	}, cordon.Account{Home: base.Home, UserTemp: base.UserTemp, UserCache: base.UserCache}, filepath.Dir(base.RunsRoot))
	return cordon.WithFixtureSignature(cfg), err
}

func startLauncher(t *testing.T, cfgPath, socket, seedRoot string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var said syncBuffer
	cmd := exec.Command(self, serveVerb, cfgPath, socket, seedRoot) //nolint:gosec // G204: this test binary; killed below or at cleanup
	cmd.Stdout, cmd.Stderr = &said, &said
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		conn, err := net.Dial("unix", socket)
		if err == nil {
			_ = conn.Close()
			return cmd
		}
		if time.Now().After(deadline) {
			t.Fatalf("the launcher never accepted: %v; it said: %s", err, said.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func serveForTest(args []string) int {
	if len(args) != 3 {
		return 2
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	fail := func(err error) int {
		logger.Error("test launcher", "error", err)
		return 1
	}
	body, err := os.ReadFile(args[0])
	if err != nil {
		return fail(err)
	}
	var base cordon.Config
	if err := json.Unmarshal(body, &base); err != nil {
		return fail(err)
	}
	cfg, err := launcherFromSettings(base)
	if err != nil {
		return fail(err)
	}
	if err := cfg.RetainLauncherClaude(); err != nil {
		logger.Error("Claude pin unavailable", "error", err)
	}
	b, err := cordon.New(cfg, cordonhost.NoForgeSeeder{})
	if err != nil {
		return fail(err)
	}
	suite, err := cordon.NewSuite(b, cordon.WithConformanceRecorder(cordonhost.ConnectionRecorder()))
	if err != nil {
		return fail(err)
	}
	server, err := cordonhost.NewServer(cordonhost.ServerConfig{
		LauncherBuild: testBuild, Classes: []cordonhost.ServedClass{{Backend: b, Suite: suite}}, Account: cordonhost.Account{Name: "runner", UID: os.Getuid()},
		SeedRoot: args[2], Logger: logger,
	})
	if err != nil {
		return fail(err)
	}
	if err := os.Remove(args[1]); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	ln, err := net.Listen("unix", args[1])
	if err != nil {
		return fail(err)
	}
	return fail(server.Serve(ln))
}

type servedHost struct {
	backend           *cordon.Backend
	socket            string
	seedRoot, scratch string
	exports           string
	clientSeeder      cordon.Seeder
	log               *syncBuffer
	ownSeeds          *countingSeeder
}

func newServedHost(t *testing.T, cfg cordon.Config, clientSeeder cordon.Seeder, configure ...func(*cordon.Backend)) *servedHost {
	t.Helper()
	h := &servedHost{
		socket: filepath.Join(shortDir(t), "l.sock"), seedRoot: filepath.Join(t.TempDir(), "seeds"),
		scratch: t.TempDir(), exports: t.TempDir(), clientSeeder: clientSeeder, log: &syncBuffer{}, ownSeeds: &countingSeeder{},
	}
	b, err := cordon.New(cfg, h.ownSeeds)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range configure {
		c(b)
	}
	h.backend = b
	suite := cordon.HostSuite(t, b, cordon.WithConformanceRecorder(cordonhost.ConnectionRecorder()))
	server, err := cordonhost.NewServer(cordonhost.ServerConfig{
		LauncherBuild: testBuild, Classes: []cordonhost.ServedClass{{Backend: b, Suite: suite}}, Account: cordonhost.Account{Name: "runner", UID: os.Getuid()},
		SeedRoot: h.seedRoot, Logger: slog.New(slog.NewTextHandler(h.log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	accepting := make(chan struct{})
	served := make(chan error, 1)
	go func() { served <- server.Serve(&announcingListener{Listener: ln, accepting: accepting}) }()
	select {
	case <-accepting:
	case err := <-served:
		t.Fatalf("Serve ended before it accepted: %v", err)
	}
	t.Cleanup(func() {
		server.Close()
		if err := <-served; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return h
}

type announcingListener struct {
	net.Listener
	accepting chan struct{}
	once      sync.Once
}

func (l *announcingListener) Accept() (net.Conn, error) {
	l.once.Do(func() { close(l.accepting) })
	return l.Listener.Accept()
}

func (h *servedHost) client(t *testing.T, rec cordon.ConformanceRecorder) *cordonhost.Client {
	t.Helper()
	c, err := cordonhost.NewClient(cordonhost.ClientConfig{
		Socket: h.socket, LauncherBuild: testBuild, Seeder: h.clientSeeder, Recorder: rec, ScratchRoot: h.scratch,
		ExportRoot: h.exports,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Detach)
	return c
}

func newClient(t *testing.T, socket string, seeder cordon.Seeder, rec cordon.ConformanceRecorder) *cordonhost.Client {
	t.Helper()
	c, err := cordonhost.NewClient(cordonhost.ClientConfig{
		Socket: socket, LauncherBuild: testBuild, Seeder: seeder, Recorder: rec, ScratchRoot: t.TempDir(),
		ExportRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Detach)
	return c
}

type moduleSeeder struct{}

func (moduleSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "README"), []byte("seeded\n"), 0o600)
}

type countingSeeder struct{ calls atomic.Int64 }

func (s *countingSeeder) FetchBaseWorktree(context.Context, string, string, string, string) error {
	s.calls.Add(1)
	return errors.New("the serving backend's own seeder was called")
}

type records struct {
	mu      sync.Mutex
	records []domain.BackendConformance
	err     error
}

func (r *records) RecordBackendConformance(_ context.Context, record domain.BackendConformance) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.records = append(r.records, record)
	return nil
}

func (r *records) kept() []domain.BackendConformance {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}

func (r *records) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func declares(b *cordon.Backend) bool {
	return slices.Equal(b.Capabilities().Snapshot(), domain.NewCapabilitySnapshot(domain.CordonedCapabilities()...))
}

func startedAgent(t *testing.T, cfg cordon.Config, runID string) int {
	t.Helper()
	worktree := cordon.Worktree(cfg, runID)
	awaitFile(t, filepath.Join(worktree, "pids"))
	return readPids(t, filepath.Join(worktree, "agent.pid"))[0]
}

func recoverReleased(t *testing.T, s seam, cfg cordon.Config, runID string) cordon.RecoveryResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	type recovered struct {
		res cordon.RecoveryResult
		err error
	}
	done := make(chan recovered, 1)
	go func() {
		res, err := s.Recover(ctx, cordon.RecoverRequest{RunID: runID, Export: cordon.ExportRequestFor(runID)})
		done <- recovered{res, err}
	}()
	if err := os.WriteFile(filepath.Join(cordon.Worktree(cfg, runID), "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("Recover: %v", got.err)
	}
	return got.res
}

func recoverReleasedCheck(t *testing.T, s seam, cfg cordon.Config, runID string) cordon.CheckResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	type recovered struct {
		res cordon.CheckResult
		err error
	}
	done := make(chan recovered, 1)
	go func() {
		res, err := s.RecoverCheck(ctx, cordon.CheckRecoverRequest{RunID: runID, MaxOutputBytes: 1 << 20})
		done <- recovered{res, err}
	}()
	if err := os.WriteFile(filepath.Join(cordon.Worktree(cfg, runID), "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("RecoverCheck: %v", got.err)
	}
	return got.res
}

func requireFailedRecovery(t *testing.T, got cordon.RecoveryResult) {
	t.Helper()
	if got.Outcome != cordon.RecoveryFailed || got.EndedBy != cordon.EndedByExited || got.ExitCode != 3 {
		t.Fatalf("Recover = %+v, want failed with exit 3", got)
	}
	transcript, err := os.ReadFile(got.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(transcript, []byte("working\n")) {
		t.Fatalf("the recovered transcript lacks the run's output: %q", transcript)
	}
}

func requireTranscript(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path) //nolint:gosec // G304: a transcript the launch under test wrote
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("transcript = %q, want %q", got, want)
	}
}

func requireSurvivorsDead(t *testing.T, cfg cordon.Config, runID string) {
	t.Helper()
	pids := readPids(t, filepath.Join(cordon.Worktree(cfg, runID), "pids"))
	if len(pids) != 3 {
		t.Fatalf("pids = %v, want three", pids)
	}
	for _, pid := range pids {
		if cordon.ProcessLive(t, pid) {
			t.Errorf("survivor %d is alive after the launch ended", pid)
		}
	}
}

func readPids(t *testing.T, path string) []int {
	t.Helper()
	body, err := os.ReadFile(path) //nolint:gosec // G304: the fake agent's file in the test's worktree
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, field := range strings.Fields(string(body)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	return pids
}

func awaitContent(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if body, err := os.ReadFile(path); err == nil && strings.Contains(string(body), want) { //nolint:gosec // G304: a file under the test's own runs root
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never held %q", path, want)
}

func awaitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%s never appeared", path)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func requireNoToken(t *testing.T, dir string, token []byte) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: a file under the test's own directories
		if err != nil {
			return err
		}
		if at := bytes.Index(body, token); at >= 0 {
			t.Errorf("%s holds the token at offset %d", path, at)
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

func shortDir(t *testing.T) string {
	t.Helper()
	created, err := os.MkdirTemp("", "cc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(created) })
	dir, err := filepath.EvalSymlinks(created)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
