package cordonhost

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestNewClientRefusesAnIncompleteConfiguration(t *testing.T) {
	t.Parallel()
	full := ClientConfig{
		Socket: "/l.sock", LauncherBuild: "build", Seeder: &countingSeeder{}, Recorder: &collectingRecorder{},
		ScratchRoot: t.TempDir(), ExportRoot: t.TempDir(),
	}
	if _, err := NewClient(full); err != nil {
		t.Fatalf("a full configuration: %v", err)
	}
	for name, edit := range map[string]func(*ClientConfig){
		"no socket":             func(c *ClientConfig) { c.Socket = "" },
		"no build":              func(c *ClientConfig) { c.LauncherBuild = "" },
		"no seeder":             func(c *ClientConfig) { c.Seeder = nil },
		"no recorder":           func(c *ClientConfig) { c.Recorder = nil },
		"relative scratch root": func(c *ClientConfig) { c.ScratchRoot = "scratch" },
		"relative export root":  func(c *ClientConfig) { c.ExportRoot = "exports" },
	} {
		cfg := full
		edit(&cfg)
		if _, err := NewClient(cfg); err == nil {
			t.Errorf("%s: NewClient accepted it", name)
		}
	}
}

func TestClientAcceptsOnlyAHellosWellFormedClassList(t *testing.T) {
	t.Parallel()
	cordoned := configurationBody{RunnerClass: domain.BackendCordonedHostProcess, Digest: digestOf("cordoned")}
	simulator := configurationBody{RunnerClass: domain.BackendUncordonedSimulatorHostProcess, Digest: digestOf("simulator")}
	if !validConfigurations([]configurationBody{cordoned, simulator}) {
		t.Fatal("the cordoned class first, then another, was refused")
	}
	for name, list := range map[string][]configurationBody{
		"empty":              nil,
		"cordoned not first": {simulator, cordoned},
		"named twice":        {cordoned, simulator, simulator},
		"not under the cordon": {cordoned, {
			RunnerClass: domain.BackendFreshVMReadOnlyVolumeHandoff, Digest: digestOf("ward"),
		}},
		"no digest": {cordoned, {RunnerClass: domain.BackendUncordonedSimulatorHostProcess}},
	} {
		if validConfigurations(list) {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClientSeedReplacesWhatAnEarlierAttemptLeft(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, "/l.sock", "build", &countingSeeder{}, &collectingRecorder{})
	stale := filepath.Join(c.cfg.ScratchRoot, "seeds", "run-1")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "left"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := c.seed(t.Context(), nil, "run-1", "owner/repo", "main", "0123456789abcdef0123456789abcdef01234567")
	if err != nil {
		t.Fatalf("seed over an earlier attempt's: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "left")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the earlier attempt's file stayed: %v", err)
	}
}

func TestKeepFailureLeavesNoStaleBodyAndNamesNoPathsForACleanEnd(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, "/l.sock", "build", &countingSeeder{}, &collectingRecorder{})
	transcript, stderr, err := c.keepFailure("run-1", &endBody{
		EndedBy: cordon.EndedByExited, ExitCode: 1,
		Transcript: &failureBody{Bytes: []byte("first")}, Stderr: &failureBody{Bytes: []byte("first")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.keepFailure("run-1", &endBody{
		EndedBy: cordon.EndedByExited, ExitCode: 1,
		Transcript: &failureBody{Bytes: []byte("second")},
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(transcript); err != nil || string(got) != "second" { //nolint:gosec // G304: the test's own scratch root
		t.Fatalf("transcript %q, %v", got, err)
	}
	if _, err := os.Lstat(stderr); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the first end's stderr stayed beside the second's: %v", err)
	}
	for _, end := range []endBody{
		{EndedBy: cordon.EndedByExited},
		{EndedBy: cordon.EndedByCanceled, ExitCode: -1},
		{Outcome: cordon.RecoveryCanceled, EndedBy: cordon.EndedByExited, ExitCode: 1},
	} {
		if transcript, stderr, err := c.keepFailure("run-2", &end); err != nil || transcript != "" || stderr != "" {
			t.Errorf("%+v named %q and %q, %v", end, transcript, stderr, err)
		}
	}
}
