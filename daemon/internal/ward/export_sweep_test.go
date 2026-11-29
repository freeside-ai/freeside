package ward

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func sweepTestRecord(runID string, outcome *HandoffJournalOutcome, exportDir string) HandoffJournalRecord {
	rec := testJournalRecord()
	rec.RunID = runID
	rec.Lease = nil
	rec.ExportDir = exportDir
	rec.Outcome = outcome
	if outcome == nil || *outcome != HandoffCompleted {
		rec.WriterComplete = false
	}
	return rec
}

func plantSweepDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte("payload\n"), 0o600); err != nil {
		t.Fatalf("write marker in %s: %v", dir, err)
	}
}

func newSweepTestBackend(t *testing.T, exportRoot string, journal HandoffJournal, logger *slog.Logger) *Backend {
	t.Helper()
	cfg := testConfig()
	cfg.ExportRoot = exportRoot
	cfg.Journal = journal
	cfg.Logger = logger
	b, err := New(stubRuntime{}, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b
}

func TestSweepUnnamedExports(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	exportRoot := filepath.Join(base, "ward-exports")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{exportRoot, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	completed := HandoffCompleted
	loss := HandoffLoss
	journal := newFakeJournal()

	// Create the replaced pair with os.MkdirTemp and ward's own prefix so this
	// test fails if ward's suffix shape ever stops matching the sweep parser.
	replacedOldPath, err := os.MkdirTemp(exportRoot, handoffExportDirPrefix+"run-replaced"+handoffExportDirMarker)
	if err != nil {
		t.Fatalf("MkdirTemp(replacedOld): %v", err)
	}
	plantSweepDir(t, replacedOldPath)
	replacedKeptPath, err := os.MkdirTemp(exportRoot, handoffExportDirPrefix+"run-replaced"+handoffExportDirMarker)
	if err != nil {
		t.Fatalf("MkdirTemp(replacedKept): %v", err)
	}
	plantSweepDir(t, replacedKeptPath)
	journal.put(sweepTestRecord("run-replaced", &completed, replacedKeptPath))

	lossDir := "freeside-handoff-run-loss-out-101"
	plantSweepDir(t, filepath.Join(exportRoot, lossDir))
	journal.put(sweepTestRecord("run-loss", &loss, ""))

	dashOutOld := "freeside-handoff-run-out-mid-out-202"
	dashOutKept := "freeside-handoff-run-out-mid-out-203"
	plantSweepDir(t, filepath.Join(exportRoot, dashOutOld))
	plantSweepDir(t, filepath.Join(exportRoot, dashOutKept))
	journal.put(sweepTestRecord("run-out-mid", &completed, filepath.Join(exportRoot, dashOutKept)))

	// A closed record whose ExportDir points outside ExportRoot must never
	// cause that outside directory to be removed, while an unnamed in-root
	// directory for the same run is still swept.
	outsideExportDir := filepath.Join(outside, "freeside-handoff-run-outside-out-111")
	plantSweepDir(t, outsideExportDir)
	outsideRunStray := "freeside-handoff-run-outside-out-112"
	plantSweepDir(t, filepath.Join(exportRoot, outsideRunStray))
	journal.put(sweepTestRecord("run-outside", &completed, outsideExportDir))

	// Base-name comparison keeps a named export protected if the state root
	// moved or is spelled through a different path.
	movedRootKept := "freeside-handoff-run-moved-out-401"
	plantSweepDir(t, filepath.Join(exportRoot, movedRootKept))
	journal.put(sweepTestRecord("run-moved", &completed, filepath.Join("/other/state/ward-exports", movedRootKept)))

	openNamedDir := "freeside-handoff-run-open-named-out-501"
	plantSweepDir(t, filepath.Join(exportRoot, openNamedDir))
	journal.put(sweepTestRecord("run-open-named", nil, filepath.Join(exportRoot, openNamedDir)))

	openUnnamedDir := "freeside-handoff-run-open-unnamed-out-502"
	plantSweepDir(t, filepath.Join(exportRoot, openUnnamedDir))
	journal.put(sweepTestRecord("run-open-unnamed", nil, ""))

	missingRecordDir := "freeside-handoff-run-missing-out-503"
	plantSweepDir(t, filepath.Join(exportRoot, missingRecordDir))

	readFailDir := "freeside-handoff-aaa-read-fail-out-601"
	plantSweepDir(t, filepath.Join(exportRoot, readFailDir))
	readErr := errors.New("fixture: journal read failed")
	journal.failGet = map[string]error{"aaa-read-fail": readErr}

	afterReadFailDir := "freeside-handoff-zzz-after-fail-out-301"
	plantSweepDir(t, filepath.Join(exportRoot, afterReadFailDir))
	journal.put(sweepTestRecord("zzz-after-fail", &loss, ""))

	invalidRecordDir := "freeside-handoff-run-invalid-out-701"
	plantSweepDir(t, filepath.Join(exportRoot, invalidRecordDir))
	invalidRec := sweepTestRecord("run-invalid", &loss, "")
	invalidRec.OwnershipToken = ""
	journal.put(invalidRec)

	wrongRunIDDir := "freeside-handoff-run-mismatch-out-702"
	plantSweepDir(t, filepath.Join(exportRoot, wrongRunIDDir))
	mismatchRec := sweepTestRecord("other-run", &loss, "")
	journal.records["run-mismatch"] = &mismatchRec

	completedNoDir := "freeside-handoff-run-completed-nodir-out-703"
	plantSweepDir(t, filepath.Join(exportRoot, completedNoDir))
	journal.put(sweepTestRecord("run-completed-nodir", &completed, ""))

	regularFile := "freeside-handoff-run-loss-out-801"
	if err := os.WriteFile(filepath.Join(exportRoot, regularFile), []byte("not a dir\n"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}

	outsideSymlinkTarget := filepath.Join(outside, "symlink-target")
	plantSweepDir(t, outsideSymlinkTarget)
	symlinkEntry := "freeside-handoff-run-loss-out-901"
	if err := os.Symlink(outsideSymlinkTarget, filepath.Join(exportRoot, symlinkEntry)); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	unrelatedNames := []string{
		"failure-evidence",
		"failure-scan-1",
		"failure-rescan-1",
		".codex-review-snapshot-stage-run-loss",
		"freeside-handoff-run-loss-out-",
		"freeside-handoff-run-loss-out-abc",
		"freeside-handoff-run-loss-out-12a",
		"freeside-handoff-BadRun-out-123",
		"freeside-handoff-run-loss-tar-123",
	}
	for _, name := range unrelatedNames {
		plantSweepDir(t, filepath.Join(exportRoot, name))
	}

	var logs bytes.Buffer
	b := newSweepTestBackend(t, exportRoot, journal, slog.New(slog.NewTextHandler(&logs, nil)))

	report, err := b.SweepUnnamedExports(context.Background())
	if err == nil {
		t.Fatal("SweepUnnamedExports = nil error, want joined errors for failed and invalid records")
	}
	if !errors.Is(err, readErr) {
		t.Errorf("error %v does not wrap injected journal read error", err)
	}
	if !strings.Contains(err.Error(), readFailDir) {
		t.Errorf("error %q does not name root-relative entry %q", err, readFailDir)
	}
	if strings.Contains(err.Error(), exportRoot) {
		t.Errorf("error %q leaks full export root path %q", err, exportRoot)
	}

	wantRemoved := []string{
		filepath.Base(replacedOldPath),
		lossDir,
		dashOutOld,
		outsideRunStray,
		afterReadFailDir,
	}
	slices.Sort(wantRemoved)
	if !slices.Equal(report.Removed, wantRemoved) {
		t.Errorf("report.Removed = %v, want %v", report.Removed, wantRemoved)
	}
	for _, name := range wantRemoved {
		if _, statErr := os.Lstat(filepath.Join(exportRoot, name)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s to be removed (lstat err=%v)", name, statErr)
		}
	}

	keptDirs := append([]string{
		filepath.Base(replacedKeptPath),
		dashOutKept,
		movedRootKept,
		openNamedDir,
		openUnnamedDir,
		missingRecordDir,
		readFailDir,
		invalidRecordDir,
		wrongRunIDDir,
		completedNoDir,
	}, unrelatedNames...)
	for _, name := range keptDirs {
		if _, statErr := os.Lstat(filepath.Join(exportRoot, name, "marker.txt")); statErr != nil {
			t.Errorf("expected directory %s to be kept intact: %v", name, statErr)
		}
	}

	if _, statErr := os.Lstat(filepath.Join(exportRoot, regularFile)); statErr != nil {
		t.Errorf("expected regular file %s to be kept: %v", regularFile, statErr)
	}
	linkInfo, statErr := os.Lstat(filepath.Join(exportRoot, symlinkEntry))
	if statErr != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Errorf("expected symlink %s to be kept as symlink (info=%v err=%v)", symlinkEntry, linkInfo, statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(outsideSymlinkTarget, "marker.txt")); statErr != nil {
		t.Errorf("expected symlink target outside export root to be untouched: %v", statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(outsideExportDir, "marker.txt")); statErr != nil {
		t.Errorf("expected journal-named directory outside export root to be untouched: %v", statErr)
	}

	// Failed: readFailDir, invalidRecordDir, wrongRunIDDir, completedNoDir.
	// Kept: 6 kept journal-checked dirs + regularFile + symlinkEntry + len(unrelatedNames).
	const wantFailed = 4
	wantKept := 6 + 2 + len(unrelatedNames)
	if report.Failed != wantFailed || report.Kept != wantKept {
		t.Errorf("report counts = (kept=%d, failed=%d), want (kept=%d, failed=%d)",
			report.Kept, report.Failed, wantKept, wantFailed)
	}
	if slices.Contains(journal.calls, "journal-get BadRun") {
		t.Errorf("sweep queried journal for invalid run ID %q: calls=%v", "BadRun", journal.calls)
	}
	if !strings.Contains(logs.String(), "swept unnamed ward exports") {
		t.Errorf("expected sweep summary log, got %q", logs.String())
	}
	for _, name := range wantRemoved {
		if !strings.Contains(logs.String(), name) {
			t.Errorf("expected sweep summary log to include removed name %q, got %q", name, logs.String())
		}
	}
}

func TestSweepUnnamedExportsPreconditionsAndMissingRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if _, err := (*Backend)(nil).SweepUnnamedExports(ctx); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("nil backend = %v, want ErrInvalidConfig", err)
	}
	if _, err := (&Backend{}).SweepUnnamedExports(ctx); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("uninitialized backend = %v, want ErrInvalidConfig", err)
	}
	if _, err := newTestBackend(t).SweepUnnamedExports(ctx); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("nil journal = %v, want ErrInvalidConfig", err)
	}

	missingRoot := filepath.Join(t.TempDir(), "does-not-exist")
	b := newSweepTestBackend(t, missingRoot, newFakeJournal(), nil)
	report, err := b.SweepUnnamedExports(ctx)
	if err != nil {
		t.Fatalf("missing root error = %v, want nil", err)
	}
	if len(report.Removed) != 0 || report.Kept != 0 || report.Failed != 0 {
		t.Errorf("missing root report = %+v, want empty", report)
	}
	if _, statErr := os.Lstat(missingRoot); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("missing root was created (err=%v)", statErr)
	}

	// A symlinked export root must be refused without touching its target.
	base := t.TempDir()
	realTarget := filepath.Join(base, "real-target")
	loss := HandoffLoss
	journal := newFakeJournal()
	journal.put(sweepTestRecord("run-loss", &loss, ""))
	targetChild := filepath.Join(realTarget, "freeside-handoff-run-loss-out-1")
	plantSweepDir(t, targetChild)
	symlinkRoot := filepath.Join(base, "symlink-root")
	if err := os.Symlink(realTarget, symlinkRoot); err != nil {
		t.Fatalf("symlink export root: %v", err)
	}
	if _, err := newSweepTestBackend(t, symlinkRoot, journal, nil).SweepUnnamedExports(ctx); err == nil {
		t.Fatal("symlinked export root = nil error, want refusal")
	}
	if _, statErr := os.Lstat(filepath.Join(targetChild, "marker.txt")); statErr != nil {
		t.Errorf("target inside symlinked export root was modified: %v", statErr)
	}

	// A non-directory export root is refused.
	fileRoot := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(fileRoot, []byte("file\n"), 0o600); err != nil {
		t.Fatalf("write file root: %v", err)
	}
	if _, err := newSweepTestBackend(t, fileRoot, journal, nil).SweepUnnamedExports(ctx); err == nil {
		t.Fatal("regular-file export root = nil error, want refusal")
	}
}

func TestSweepUnnamedExportsContinuesAfterFailedRemoval(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 0500 does not block removal")
	}

	exportRoot := t.TempDir()
	loss := HandoffLoss
	journal := newFakeJournal()
	journal.put(sweepTestRecord("run-a", &loss, ""))
	journal.put(sweepTestRecord("run-b", &loss, ""))

	lockedName := "freeside-handoff-run-a-out-1"
	lockedNested := filepath.Join(exportRoot, lockedName, "nested")
	plantSweepDir(t, lockedNested)
	if err := os.Chmod(lockedNested, 0o500); err != nil { //nolint:gosec // G302: read-only directory fixture so RemoveAll fails
		t.Fatalf("chmod 0500: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedNested, 0o700) }) //nolint:gosec // G302: restore owner-only perms for temp-dir cleanup

	removableName := "freeside-handoff-run-b-out-2"
	plantSweepDir(t, filepath.Join(exportRoot, removableName))

	report, err := newSweepTestBackend(t, exportRoot, journal, nil).SweepUnnamedExports(context.Background())
	if err == nil {
		t.Fatal("SweepUnnamedExports = nil error, want error for locked directory")
	}
	if !strings.Contains(err.Error(), lockedName) {
		t.Errorf("error %q does not name root-relative entry %q", err, lockedName)
	}
	if strings.Contains(err.Error(), exportRoot) {
		t.Errorf("error %q leaks full export root path %q", err, exportRoot)
	}
	if report.Failed != 1 || !slices.Equal(report.Removed, []string{removableName}) {
		t.Errorf("report = %+v, want Failed=1 and Removed=[%s]", report, removableName)
	}
	if _, statErr := os.Lstat(filepath.Join(exportRoot, lockedName)); statErr != nil {
		t.Errorf("locked directory %s unexpectedly missing: %v", lockedName, statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(exportRoot, removableName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("removable directory %s survived after earlier failure (err=%v)", removableName, statErr)
	}
}
