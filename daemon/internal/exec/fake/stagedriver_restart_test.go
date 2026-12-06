package fake_test

import (
	"errors"
	"io"
	"os"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func reopenStageDriver(t *testing.T, dir string) *fake.StageDriver {
	t.Helper()
	d, err := fake.NewStageDriverAt(dir)
	if err != nil {
		t.Fatalf("reopen stage driver at %s: %v", dir, err)
	}
	return d
}

func TestStageDriverRestartBeforeIntentDispatch(t *testing.T) {
	dir := t.TempDir()
	d, err := fake.NewStageDriverAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.Script("inv-1", fake.StageScript{
		RunningInspects: 1,
		Outcome:         fake.OutcomeComplete,
		Result:          exec.StageResult{HeadSHA: "cafebabe", Summary: "ran after restart"},
	})

	d = reopenStageDriver(t, dir)
	if err := d.Start(t.Context(), "inv-1", exec.StartSpec{RunID: "run-1"}); err != nil {
		t.Fatalf("start after restart must succeed (no phantom intent): %v", err)
	}
	inspectUntilTerminalOrGone(t, d, "inv-1")
	result, err := d.Collect(t.Context(), "inv-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != exec.StatusCompleted || result.InvocationID != "inv-1" {
		t.Errorf("result = %+v; want inv-1, completed", result)
	}
}

func TestStageDriverRestartAfterIntentBeforeResult(t *testing.T) {
	dir := t.TempDir()
	d, err := fake.NewStageDriverAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.Script("inv-1", fake.StageScript{
		RunningInspects: 2,
		Outcome:         fake.OutcomeComplete,
		Result:          exec.StageResult{HeadSHA: "cafebabe", Summary: "never delivered"},
	})
	if err := d.Start(t.Context(), "inv-1", exec.StartSpec{RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	if status, err := d.Inspect(t.Context(), "inv-1"); err != nil || status.Status != exec.StatusRunning {
		t.Fatalf("pre-restart inspect = %v, %v; want running", status, err)
	}

	d = reopenStageDriver(t, dir)
	if status, err := d.Inspect(t.Context(), "inv-1"); err != nil || status.Status != exec.StatusGone {
		t.Errorf("inspect after restart = %v, %v; want gone (session lost)", status, err)
	}
	if _, err := d.Collect(t.Context(), "inv-1"); !errors.Is(err, exec.ErrNoResult) {
		t.Errorf("collect after restart = %v, want ErrNoResult", err)
	}
	if err := d.Start(t.Context(), "inv-1", exec.StartSpec{RunID: "run-1"}); !errors.Is(err, exec.ErrDuplicateStart) {
		t.Errorf("re-start of a committed intent = %v, want ErrDuplicateStart", err)
	}
}

func TestStageDriverRestartAfterResultBeforeAcceptance(t *testing.T) {
	dir := t.TempDir()
	d, err := fake.NewStageDriverAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.Script("inv-1", fake.StageScript{
		Outcome: fake.OutcomeComplete,
		Result:  exec.StageResult{HeadSHA: "cafebabe", Artifacts: []domain.Digest{"sha256:x"}, Summary: "committed, then died"},
	})
	if err := d.Start(t.Context(), "inv-1", exec.StartSpec{RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	inspectUntilTerminalOrGone(t, d, "inv-1")

	acc := newAcceptor()
	before, err := d.Collect(t.Context(), "inv-1")
	if err != nil {
		t.Fatal(err)
	}
	if !acc.accept(t, "inv-1", before) {
		t.Fatal("first delivery must be accepted")
	}

	d = reopenStageDriver(t, dir)
	if status, err := d.Inspect(t.Context(), "inv-1"); err != nil || status.Status != exec.StatusGone {
		t.Errorf("inspect after restart = %v, %v; want gone (session lost, result durable)", status, err)
	}
	after, err := d.Collect(t.Context(), "inv-1")
	if err != nil {
		t.Fatalf("committed result must survive restart: %v", err)
	}
	if acc.accept(t, "inv-1", after) {
		t.Error("post-restart delivery accepted as a new result; the workflow would advance twice")
	}
}

func TestStageDriverRestartTranscriptSurvives(t *testing.T) {
	dir := t.TempDir()
	d, err := fake.NewStageDriverAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.Script("inv-1", fake.StageScript{
		Outcome:    fake.OutcomeComplete,
		Result:     exec.StageResult{Summary: "with transcript"},
		Transcript: []byte("agent transcript\n"),
	})
	if err := d.Start(t.Context(), "inv-1", exec.StartSpec{}); err != nil {
		t.Fatal(err)
	}

	d = reopenStageDriver(t, dir)
	r, err := d.Stream(t.Context(), "inv-1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if string(b) != "agent transcript\n" {
		t.Errorf("transcript after restart = %q", b)
	}
}

func TestStageDriverPersistFailurePanics(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("write-permission bits are ignored when running as root")
	}
	dir := t.TempDir()
	d, err := fake.NewStageDriverAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // test dir perms, not a file
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // test dir perms, not a file

	defer func() {
		if recover() == nil {
			t.Error("Script on an unwritable persistence dir did not panic")
		}
	}()
	d.Script("inv-1", fake.StageScript{Outcome: fake.OutcomeComplete})
}
