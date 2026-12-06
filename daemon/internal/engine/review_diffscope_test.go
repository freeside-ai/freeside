package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestReviewedDiffScopeResolvesReviewedChange(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runRemediationGit(t, repo, nil, "init", "-q", "-b", "main", "--object-format=sha1")
	writeReviewedFile(t, repo, "mod.txt", "keep-1\nold-2\nkeep-3\n")
	writeReviewedFile(t, repo, "steady.txt", "unchanged\n")
	writeReviewedFile(t, repo, "del.txt", "gone-1\ngone-2\n")
	writeReviewedFile(t, repo, "empty-del.txt", "")
	writeReviewedFile(t, repo, "mode.sh", "#!/bin/sh\necho\n")
	writeReviewedFile(t, repo, "bin.dat", "\x00\x01bin\x02")
	runRemediationGit(t, repo, nil, "add", "-A")
	runRemediationGit(t, repo, nil, "commit", "-q", "-m", "base")
	baseSHA := strings.TrimSpace(string(runRemediationGit(t, repo, nil, "rev-parse", "HEAD")))

	writeReviewedFile(t, repo, "mod.txt", "keep-1\nNEW-2\nkeep-3\n")
	writeReviewedFile(t, repo, "add.txt", "added-1\nadded-2\n")
	if err := os.Remove(filepath.Join(repo, "del.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "empty-del.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(repo, "mode.sh"), 0o755); err != nil { //nolint:gosec // G302: the exec bit is the deliberate mode change under test
		t.Fatal(err)
	}
	writeReviewedFile(t, repo, "bin.dat", "\x00\x01BIN\x02\xff\xfe")
	writeReviewedFile(t, repo, "empty-add.txt", "")
	runRemediationGit(t, repo, nil, "add", "-A")
	runRemediationGit(t, repo, nil, "commit", "-q", "-m", "head")
	headSHA := strings.TrimSpace(string(runRemediationGit(t, repo, nil, "rev-parse", "HEAD")))

	scope, err := reviewedDiffScope(t.Context(), t.TempDir(), repo, baseSHA, headSHA)
	if err != nil {
		t.Fatal(err)
	}

	loc := func(path string, start, end int) *domain.FindingLocation {
		return &domain.FindingLocation{Path: path, StartLine: start, EndLine: end}
	}
	cases := []struct {
		name string
		loc  *domain.FindingLocation
		want bool
	}{
		{"modified changed line overlaps", loc("mod.txt", 2, 2), true},
		{"modified unchanged line fails closed", loc("mod.txt", 1, 1), false},
		{"added file line overlaps", loc("add.txt", 1, 2), true},
		{"deleted file whole-file overlaps", loc("del.txt", 0, 0), true},
		{"deleted file concrete line fails closed", loc("del.txt", 1, 1), false},
		{"deleted empty file whole-file overlaps", loc("empty-del.txt", 0, 0), true},
		{"deleted empty file concrete line fails closed", loc("empty-del.txt", 1, 1), false},
		{"mode-only change whole-file overlaps", loc("mode.sh", 0, 0), true},
		{"binary change whole-file overlaps", loc("bin.dat", 0, 0), true},
		{"binary change concrete line fails closed", loc("bin.dat", 1, 1), false},
		{"added empty file whole-file overlaps", loc("empty-add.txt", 0, 0), true},
		{"untouched path fails closed", loc("steady.txt", 1, 1), false},
		{"whole-file on untouched path fails closed", loc("steady.txt", 0, 0), false},
		{"nil location fails closed", nil, false},
	}
	for _, tc := range cases {
		if got := scope.Overlaps(tc.loc); got != tc.want {
			t.Errorf("%s: Overlaps = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestReviewedDiffScopeFailsOnNonRepositoryCheckout(t *testing.T) {
	t.Parallel()
	if _, err := reviewedDiffScope(
		t.Context(), t.TempDir(), t.TempDir(),
		strings.Repeat("a", 40), strings.Repeat("b", 40),
	); err == nil {
		t.Fatal("reviewedDiffScope over a non-repository checkout returned no error")
	}
}

func TestReviewedDiffScopeSignatureChangeRequiresChangedLocation(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, "src"), 0o750); err != nil {
		t.Fatal(err)
	}
	runRemediationGit(t, repo, nil, "init", "-q", "-b", "main", "--object-format=sha1")
	writeReviewedFile(t, repo, "src/capacity.js", "export function canReserve(used, capacity) {\n  return used < capacity;\n}\n")
	runRemediationGit(t, repo, nil, "add", "-A")
	runRemediationGit(t, repo, nil, "commit", "-q", "-m", "base")
	base := strings.TrimSpace(string(runRemediationGit(t, repo, nil, "rev-parse", "HEAD")))
	writeReviewedFile(t, repo, "src/capacity.js", "export function canReserve(used, capacity, count = 1) {\n  return used < capacity;\n}\n")
	runRemediationGit(t, repo, nil, "commit", "-qam", "candidate")
	head := strings.TrimSpace(string(runRemediationGit(t, repo, nil, "rev-parse", "HEAD")))
	scope, err := reviewedDiffScope(t.Context(), t.TempDir(), repo, base, head)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		line int
		want bool
	}{{1, true}, {2, false}} {
		location := &domain.FindingLocation{Path: "src/capacity.js", StartLine: tc.line, EndLine: tc.line}
		if got := scope.Overlaps(location); got != tc.want {
			t.Errorf("signature-only change, line %d: overlap = %t, want %t", tc.line, got, tc.want)
		}
	}
}

func TestReviewedDiffScopePureDeletionUsesWholeFileLocation(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runRemediationGit(t, repo, nil, "init", "-q", "-b", "main", "--object-format=sha1")
	writeReviewedFile(t, repo, "capacity.js", "export function reserve(used, capacity, count) {\n  if (used + count > capacity) throw new Error('full');\n  return used + count;\n}\n")
	runRemediationGit(t, repo, nil, "add", "-A")
	runRemediationGit(t, repo, nil, "commit", "-q", "-m", "base")
	base := strings.TrimSpace(string(runRemediationGit(t, repo, nil, "rev-parse", "HEAD")))
	writeReviewedFile(t, repo, "capacity.js", "export function reserve(used, capacity, count) {\n  return used + count;\n}\n")
	runRemediationGit(t, repo, nil, "commit", "-qam", "candidate")
	head := strings.TrimSpace(string(runRemediationGit(t, repo, nil, "rev-parse", "HEAD")))
	scope, err := reviewedDiffScope(t.Context(), t.TempDir(), repo, base, head)
	if err != nil {
		t.Fatal(err)
	}
	for line := 1; line <= 3; line++ {
		location := &domain.FindingLocation{Path: "capacity.js", StartLine: line, EndLine: line}
		if scope.Overlaps(location) {
			t.Errorf("pure deletion accepted unchanged candidate line %d", line)
		}
	}
	if !scope.Overlaps(&domain.FindingLocation{Path: "capacity.js"}) {
		t.Error("pure deletion rejected the touched path's whole-file location")
	}
}

func TestReviewedDiffScopeRendersRenameAsDeleteAndAdd(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	runRemediationGit(t, repo, nil, "init", "-q", "-b", "main", "--object-format=sha1")
	writeReviewedFile(t, repo, "renamed-src.txt", "line-a\nline-b\nline-c\nline-d\nline-e\n")
	runRemediationGit(t, repo, nil, "add", "-A")
	runRemediationGit(t, repo, nil, "commit", "-q", "-m", "base")
	baseSHA := strings.TrimSpace(string(runRemediationGit(t, repo, nil, "rev-parse", "HEAD")))

	if err := os.Remove(filepath.Join(repo, "renamed-src.txt")); err != nil {
		t.Fatal(err)
	}
	writeReviewedFile(t, repo, "renamed-dst.txt", "line-a\nline-b\nline-c\nline-d\nZZZ\n")
	runRemediationGit(t, repo, nil, "add", "-A")
	runRemediationGit(t, repo, nil, "commit", "-q", "-m", "head")
	headSHA := strings.TrimSpace(string(runRemediationGit(t, repo, nil, "rev-parse", "HEAD")))

	scope, err := reviewedDiffScope(t.Context(), t.TempDir(), repo, baseSHA, headSHA)
	if err != nil {
		t.Fatal(err)
	}
	if !scope.Overlaps(&domain.FindingLocation{Path: "renamed-src.txt", StartLine: 0, EndLine: 0}) {
		t.Error("candidate-deleted file whole-file location did not overlap; rename detection was not disabled")
	}
	if !scope.Overlaps(&domain.FindingLocation{Path: "renamed-dst.txt", StartLine: 5, EndLine: 5}) {
		t.Error("added file changed line did not overlap")
	}
}

func writeReviewedFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
