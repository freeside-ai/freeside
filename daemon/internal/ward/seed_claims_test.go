package ward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func seedClaimsSourceBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func seedClaimsStage(t *testing.T, cfg Config, dir string) (string, error) {
	t.Helper()
	return stageSeedSource(cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir())
}

func seedClaimsReason(t *testing.T, err error) string {
	t.Helper()
	var failure *ConformanceFailure
	if !errors.As(err, &failure) {
		t.Fatalf("error = %v, want a ConformanceFailure", err)
	}
	return failure.Reason
}

func TestStageSeedSourceRefusesCanonicalConfigGrowthPastTheRemainingBudget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := writeSeedCheckout(t, root, testBaseSHA)
	cfg := testConfig()
	cfg.SeedRoot = root
	cfg.MaxSeedBytes = seedClaimsSourceBytes(t, dir)
	_, err := seedClaimsStage(t, cfg, dir)
	if got := seedClaimsReason(t, err); got != seedConfigOverBudgetReason {
		t.Fatalf("reason = %q, want %q", got, seedConfigOverBudgetReason)
	}
}

func TestHandoffNamesTheWorkspaceVolumeWhenTheCanonicalConfigOutgrowsIt(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	hs.WorkspaceSizeMB = 1
	filler := (int64(1) << 20) - seedClaimsSourceBytes(t, hs.Seed.SourceDir)
	if err := os.WriteFile(filepath.Join(hs.Seed.SourceDir, "filler.bin"), bytes.Repeat([]byte("x"), int(filler)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := fx.backend(t).Handoff(context.Background(), hs)
	if got := seedClaimsReason(t, err); got != "seed source exceeds the 1 MiB workspace volume" {
		t.Fatalf("reason = %q, want the 1 MiB workspace volume named", got)
	}
}

func TestStageSeedSourceGivesEveryUnopenableSourceTheSameReasonAndALexicalEscapeItsOwn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig()
	cfg.SeedRoot = root

	outside := writeSeedCheckout(t, t.TempDir(), testBaseSHA)
	_, err := seedClaimsStage(t, cfg, outside)
	if got := seedClaimsReason(t, err); got != "seed source does not resolve under the daemon's seed root" {
		t.Errorf("lexically outside: reason = %q", got)
	}

	escaping := filepath.Join(root, "escaping")
	if err := os.Symlink(outside, escaping); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "afile")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	const unopenable = "seed source could not be opened under the daemon's seed root"
	for name, source := range map[string]string{
		"symlink escaping the anchor": escaping,
		"absent":                      filepath.Join(root, "absent"),
		"not a directory":             file,
	} {
		_, err := seedClaimsStage(t, cfg, source)
		if got := seedClaimsReason(t, err); got != unopenable {
			t.Errorf("%s: reason = %q, want %q", name, got, unopenable)
		}
	}
}

func TestStageSeedSourceNamesASymlinkSeparatelyFromOtherIrregularEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig()
	cfg.SeedRoot = root
	dir := writeSeedCheckout(t, root, testBaseSHA)
	if err := os.Symlink("README.md", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	_, err := seedClaimsStage(t, cfg, dir)
	if got := seedClaimsReason(t, err); got != "seed source contains a symbolic link" {
		t.Errorf("symlink: reason = %q", got)
	}

	fifoRoot := t.TempDir()
	cfg.SeedRoot = fifoRoot
	fifoDir := writeSeedCheckout(t, fifoRoot, testBaseSHA)
	if err := syscall.Mkfifo(filepath.Join(fifoDir, "pipe"), 0o600); err != nil {
		t.Skipf("mkfifo unsupported here: %v", err)
	}
	_, err = seedClaimsStage(t, cfg, fifoDir)
	if got := seedClaimsReason(t, err); got != "seed source contains a non-regular file" {
		t.Errorf("fifo: reason = %q", got)
	}
}

func TestStageSeedSourceDigestsAnEmptyDirectoryButNotDirectoryModes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig()
	cfg.SeedRoot = root
	dir := writeSeedCheckout(t, root, testBaseSHA)
	baseline, err := seedClaimsStage(t, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	injected := filepath.Join(dir, ".git", "rebase-apply")
	if err := os.Mkdir(injected, 0o700); err != nil {
		t.Fatal(err)
	}
	withEmpty, err := seedClaimsStage(t, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if withEmpty == baseline {
		t.Error("an injected empty directory left the tree digest unchanged")
	}
	if err := os.Chmod(injected, 0o750); err != nil { //nolint:gosec // a directory mode change is the property under test
		t.Fatal(err)
	}
	rechmodded, err := seedClaimsStage(t, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if rechmodded != withEmpty {
		t.Error("a directory mode change changed the tree digest; git does not track directory modes")
	}
}

func TestStageSeedSourceDigestsOnlyTheUserExecuteBitBecauseGitRecordsNoOther(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig()
	cfg.SeedRoot = root
	dir := writeSeedCheckout(t, root, testBaseSHA)
	script := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o644); err != nil { //nolint:gosec // file modes are the property under test
		t.Fatal(err)
	}
	plain, err := seedClaimsStage(t, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(script, 0o655); err != nil { //nolint:gosec // file modes are the property under test
		t.Fatal(err)
	}
	groupExecutable, err := seedClaimsStage(t, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if groupExecutable != plain {
		t.Error("a group or other execute bit changed the tree digest")
	}
}

func TestCopySeedFileStopsWritingOneBytePastTheBudget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), bytes.Repeat([]byte("x"), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close() //nolint:errcheck // read-only handle
	destDir := t.TempDir()
	destination, err := os.OpenRoot(destDir)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close() //nolint:errcheck // test-owned destination handle
	_, _, _, err = copySeedFile(source, destination, "big.bin", 10)
	if got := seedClaimsReason(t, err); got != seedOverBudgetReason {
		t.Fatalf("reason = %q, want %q", got, seedOverBudgetReason)
	}
	info, err := os.Stat(filepath.Join(destDir, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 11 {
		t.Fatalf("snapshot holds %d bytes, want the 10-byte budget plus the one byte that proves it over", info.Size())
	}
}

func TestFindPathRendersPathsTheWayFindPrintsThem(t *testing.T) {
	t.Parallel()
	for rel, want := range map[string]string{".": ".", "a": "./a", filepath.Join("a", "b"): "./a/b"} {
		if got := findPath(rel); got != want {
			t.Errorf("findPath(%q) = %q, want %q", rel, got, want)
		}
	}
}

func TestDigestLinesHashesBytewiseSortedNewlineTerminatedLinesLikeSortSha256sum(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("B\na\nb\n"))
	if got := digestLines([]string{"b", "a", "B"}); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("digestLines = %q, want the digest of the C-locale sorted, newline-terminated lines", got)
	}
}

func TestCheckCanonicalSeedWorkspaceCleanNamesASkipWorktreeEdit(t *testing.T) {
	t.Parallel()
	dir := initLiveSeedCheckout(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	commitLiveSeedCheckout(t, dir)
	rungitLive(t, dir, "update-index", "--skip-worktree", "README.md")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkCanonicalSeedWorkspaceClean(context.Background(), dir, testConfig().MaxSeedEntries)
	if got := seedClaimsReason(t, err); got != "workspace not clean: README.md" {
		t.Errorf("reason = %q, want the skip-worktree path named", got)
	}
}

func TestHandoffCopiesThePrivateCanonicalSnapshotIntoTheSeederNeverTheCallersCheckout(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	names := namesFor(hs.RunID)
	var staged []string
	fx.rt.onCopyIntoContainer = func(id, hostDir, targetDir string) error {
		if id != names.Seeder || targetDir != fx.cfg.SeedStageDir {
			return nil
		}
		staged = append(staged, hostDir)
		config, err := os.ReadFile(filepath.Join(hostDir, ".git", "config")) //nolint:gosec // the staged snapshot under the test's temp root
		if err != nil || !bytes.Contains(config, []byte("[user]\n")) {
			t.Errorf("staged config = %q, %v; want the canonical snapshot config", config, err)
		}
		return nil
	}
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	if err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	if len(staged) != 1 || staged[0] == hs.Seed.SourceDir {
		t.Fatalf("staged %q, want one copy of a snapshot other than the caller's %q", staged, hs.Seed.SourceDir)
	}
}

type seedClaimsWedgedCopyRuntime struct{ stubRuntime }

func (seedClaimsWedgedCopyRuntime) CopyIntoContainer(ctx context.Context, _, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestCopyIntoSeederEndsAWedgedCopyAtItsOwnSeedTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ops := runtimeOps{rt: seedClaimsWedgedCopyRuntime{}, cfg: runtimeOpsConfig{SeedTimeout: time.Minute}}
		start := time.Now()
		err := ops.copyIntoSeeder(context.Background(), "seeder", t.TempDir(), "/stage")
		wantCheckFailure(t, err, CheckWorkspaceSeeding)
		if elapsed := time.Since(start); elapsed != time.Minute {
			t.Fatalf("copy ended after %s, want the one-minute seed timeout", elapsed)
		}
	})
}

func TestHandoffBaseMismatchEchoesNeitherBase(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	observed := strings.Repeat("b", 40)
	root := t.TempDir()
	hs.Seed.SourceDir = writeSeedCheckout(t, root, observed)
	fx.cfg.SeedRoot = root
	_, err := fx.backend(t).Handoff(context.Background(), hs)
	wantCheckFailure(t, err, CheckObservedBaseIdentity)
	if strings.Contains(err.Error(), observed) || strings.Contains(err.Error(), hs.Seed.Base.BaseSHA) {
		t.Fatalf("base mismatch echoed a base: %v", err)
	}
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffRemovesTheBaseProofArchiveBeforeTheWriterIsCreated(t *testing.T) {
	fx := newHandoffFixture(t)
	fx.isolateScratch(t)
	hs := fx.seed(t)
	names := namesFor(hs.RunID)
	checked := false
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name != names.Agent {
			return nil
		}
		checked = true
		left, err := filepath.Glob(filepath.Join(fx.scratchRoot, "freeside-handoff-"+hs.RunID+"-base-*"))
		if err != nil || len(left) != 0 {
			t.Errorf("base proof archive dirs at writer create = %q, %v; want none", left, err)
		}
		return nil
	}
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	if err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	if !checked {
		t.Fatal("the writer was never created")
	}
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffTeardownRemovesBaseProofDirWhenReadBaseProofRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a read-only directory")
	}
	fx := newHandoffFixture(t)
	fx.isolateScratch(t)
	hs := fx.seed(t)
	names := namesFor(hs.RunID)
	var baseDir string
	verifiedStillPresent := false
	fx.rt.onExport = func(id string, _ io.Writer) error {
		if id != names.Observer {
			return nil
		}
		matches, err := filepath.Glob(filepath.Join(fx.scratchRoot, "freeside-handoff-"+hs.RunID+"-base-*"))
		if err != nil {
			return fmt.Errorf("glob base proof archive dir: %w", err)
		}
		if len(matches) != 1 {
			return fmt.Errorf("base proof archive dirs = %q; want one", matches)
		}
		baseDir = matches[0]
		t.Cleanup(func() { _ = os.Chmod(baseDir, 0o700) }) //nolint:gosec // test-owned directory
		return os.Chmod(baseDir, 0o500)                    //nolint:gosec // test-owned directory
	}
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id != names.Observer {
			return false, nil
		}
		if baseDir == "" {
			return false, errors.New("observer export did not capture base proof archive dir")
		}
		if _, err := os.Stat(baseDir); err != nil {
			return false, fmt.Errorf("base proof archive dir missing before teardown retry: %w", err)
		}
		verifiedStillPresent = true
		if err := os.Chmod(baseDir, 0o700); err != nil { //nolint:gosec // test-owned directory
			return false, err
		}
		return false, nil
	}
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	if err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	if !verifiedStillPresent {
		t.Fatal("observer delete hook never verified the failed first removal")
	}
	if _, err := os.Stat(baseDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("os.Stat(%q) after Handoff = %v, want os.ErrNotExist", baseDir, err)
	}
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestPrepareCodexReviewWorkspaceTeardownRemovesBaseProofDirWhenReadBaseProofRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a read-only directory")
	}
	fx := newHandoffFixture(t)
	fx.isolateScratch(t)
	seedSpec := fx.seed(t)
	backend := fx.codexReviewLifecycle(t)
	const runID = "review-base-teardown"
	names := namesFor(runID)
	var baseDir string
	verifiedStillPresent := false
	fx.rt.onExport = func(id string, _ io.Writer) error {
		if id != names.Observer {
			return nil
		}
		matches, err := filepath.Glob(filepath.Join(fx.scratchRoot, "freeside-handoff-"+runID+"-base-*"))
		if err != nil {
			return fmt.Errorf("glob base proof archive dir: %w", err)
		}
		if len(matches) != 1 {
			return fmt.Errorf("base proof archive dirs = %q; want one", matches)
		}
		baseDir = matches[0]
		t.Cleanup(func() { _ = os.Chmod(baseDir, 0o700) }) //nolint:gosec // test-owned directory
		return os.Chmod(baseDir, 0o500)                    //nolint:gosec // test-owned directory
	}
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id != names.Observer {
			return false, nil
		}
		if baseDir == "" {
			return false, errors.New("observer export did not capture base proof archive dir")
		}
		if _, err := os.Stat(baseDir); err != nil {
			return false, fmt.Errorf("base proof archive dir missing before teardown retry: %w", err)
		}
		verifiedStillPresent = true
		if err := os.Chmod(baseDir, 0o700); err != nil { //nolint:gosec // test-owned directory
			return false, err
		}
		return false, nil
	}
	if _, err := backend.PrepareCodexReviewWorkspace(
		t.Context(), &fakeCodexReviewJournal{}, runID, seedSpec.Seed.SourceDir, seedSpec.Seed.Base, 64,
	); err != nil {
		t.Fatalf("PrepareCodexReviewWorkspace = %v", err)
	}
	if !verifiedStillPresent {
		t.Fatal("observer delete hook never verified the failed first removal")
	}
	if _, err := os.Stat(baseDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("os.Stat(%q) after PrepareCodexReviewWorkspace = %v, want os.ErrNotExist", baseDir, err)
	}
}

type seedClaimsFailingCopyRuntime struct{ stubRuntime }

func (seedClaimsFailingCopyRuntime) CopyIntoContainer(context.Context, string, string, string) error {
	return errors.New("copy refused")
}

func TestCopyIntoSeederFailureNamesTheDestinationAndNeverTheHostSource(t *testing.T) {
	t.Parallel()
	hostDir := filepath.Join(t.TempDir(), "host-source-checkout")
	ops := runtimeOps{rt: seedClaimsFailingCopyRuntime{}, cfg: runtimeOpsConfig{SeedTimeout: time.Minute}}
	err := ops.copyIntoSeeder(context.Background(), "seeder", hostDir, "/stage")
	reason := seedClaimsReason(t, err)
	if !strings.Contains(reason, "/stage") || strings.Contains(err.Error(), hostDir) {
		t.Fatalf("copy failure = %q, want the destination /stage named and the host source %q absent", err, hostDir)
	}
}
