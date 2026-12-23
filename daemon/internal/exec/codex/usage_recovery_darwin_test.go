package codex

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const usageHolderParentEnv = "FREESIDE_TEST_USAGE_HOLDER_PARENT"

func stagedUsageSession(t *testing.T, parent string, provider usageTransport) error {
	t.Helper()
	cli := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(cli, []byte("never executed"), 0o500); err != nil { //nolint:gosec // G306: session refuses a CLI without an execute bit
		t.Fatal(err)
	}
	snapshot, req := usageFixture(t, usageFloor+usageDeadline)
	relay := &usageRelay{transport: provider}
	reader := UsageReader{CLI: cli, SHA256: liveFileSHA256(t, cli), ScratchParent: parent}
	return reader.session(t.Context(), snapshot, req.Enrollment.AccountBinding, relay, relay, func(ctx context.Context, root string) error {
		if err := stageHome(root, relay, snapshot, ""); err != nil {
			return err
		}
		get, err := http.NewRequestWithContext(ctx, http.MethodGet, relay.url()+usagePath, nil)
		if err != nil {
			return err
		}
		get.Header.Set("ChatGPT-Account-ID", "synthetic")
		resp, err := (&http.Client{Transport: &http.Transport{}}).Do(get)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	})
}

func TestUsageHolderProcess(t *testing.T) {
	t.Parallel()
	parent := os.Getenv(usageHolderParentEnv)
	if parent == "" {
		return
	}
	err := stagedUsageSession(t, parent, func(req *http.Request) (*http.Response, error) {
		fmt.Println("reading")
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	t.Fatalf("the read ended before the kill: %v", err)
}

func TestKilledUsageReadLeavesNoSnapshot(t *testing.T) {
	t.Parallel()
	parent := filepath.Join(t.TempDir(), "codex-usage")
	cmd := exec.Command(os.Args[0], "-test.run=^TestUsageHolderProcess$") //nolint:gosec // G204: this test binary with a fixed argument
	cmd.Env = append(os.Environ(), usageHolderParentEnv+"="+parent)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "reading" {
		t.Fatalf("holder reported %q: %v", line, err)
	}
	staged, err := filepath.Glob(filepath.Join(parent, usageDirPrefix+"*", "home", "auth.json"))
	if err != nil || len(staged) != 1 {
		t.Fatalf("staged snapshots during the read = %q, %v, want one", staged, err)
	}
	if err := RecoverUsageSnapshots(parent, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(staged[0]); err != nil {
		t.Fatalf("recovery touched a live read's snapshot: %v", err)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if _, err := os.Lstat(staged[0]); err != nil {
		t.Fatalf("the kill left no snapshot to recover: %v", err)
	}
	if err := RecoverUsageSnapshots(parent, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(staged[0]); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the killed read's snapshot is still on disk: %v", err)
	}
	if left, err := os.ReadDir(parent); err != nil || len(left) != 0 {
		t.Fatalf("left after recovery = %v, %v, want nothing", left, err)
	}
}
