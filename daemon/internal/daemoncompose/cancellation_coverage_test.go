package daemoncompose

import (
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestTaskCancellationCoverageSurvivesRestartAndEpochChange(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "coverage.json")
	coverage, err := OpenCancellationCoverage(path, "epoch", []domain.TaskID{"old"})
	if err != nil {
		t.Fatal(err)
	}
	if coverage.Covers("old", "epoch") == nil || coverage.Covers("new", "restored") == nil {
		t.Fatal("unknown ownership was accepted")
	}
	restored, err := OpenCancellationCoverage(path, "epoch", []domain.TaskID{"old", "new"})
	if err != nil {
		t.Fatal(err)
	}
	if err := restored.Covers("new", "epoch"); err != nil {
		t.Fatal(err)
	}
}
