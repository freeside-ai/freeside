package diffscope_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/diffscope"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const fixtureDiff = `diff --git a/daemon/main.go b/daemon/main.go
index 1111111..2222222 100644
--- a/daemon/main.go
+++ b/daemon/main.go
@@ -10,0 +11,3 @@ func main() {
+	a()
+	b()
+	c()
@@ -20,2 +24,0 @@ func teardown() {
-	old()
-	older()
diff --git a/daemon/old.go b/daemon/old.go
deleted file mode 100644
index 3333333..0000000 100644
--- a/daemon/old.go
+++ /dev/null
@@ -1,3 +0,0 @@
-package old
-
-func gone() {}
`

func loc(path string, start, end int) *domain.FindingLocation {
	return &domain.FindingLocation{Path: path, StartLine: start, EndLine: end}
}

func TestOverlaps(t *testing.T) {
	d, err := diffscope.Parse(fixtureDiff)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	cases := []struct {
		name string
		loc  *domain.FindingLocation
		want bool
	}{
		{"overlapping range accepted", loc("daemon/main.go", 12, 12), true},
		{"non-overlapping range rejected", loc("daemon/main.go", 14, 20), false},
		{"pure-deletion hunk adds no new-side line", loc("daemon/main.go", 24, 24), false},
		{"nil location rejected", nil, false},
		{"path absent from the diff rejected", loc("daemon/other.go", 12, 12), false},
		{"whole-file accepted for a touched path", loc("daemon/main.go", 0, 0), true},
		{"whole-file accepted for a deleted path", loc("daemon/old.go", 0, 0), true},
		{"line range rejected for a deleted path", loc("daemon/old.go", 2, 2), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := d.Overlaps(tc.loc); got != tc.want {
				t.Errorf("Overlaps(%+v) = %v, want %v", tc.loc, got, tc.want)
			}
		})
	}
}

func TestParseSingleLineHunk(t *testing.T) {
	d, err := diffscope.Parse("--- a/x.go\n+++ b/x.go\n@@ -5 +6 @@\n-old\n+one\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !d.Overlaps(loc("x.go", 6, 6)) {
		t.Error("single-line hunk should place a change at new line 6")
	}
	if d.Overlaps(loc("x.go", 7, 7)) {
		t.Error("single-line hunk should not extend past new line 6")
	}
}

func TestParseBodyLinesLookingLikeHeaders(t *testing.T) {
	diff := "diff --git a/x.sql b/x.sql\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/x.sql\n" +
		"+++ b/x.sql\n" +
		"@@ -5,1 +5,0 @@\n" +
		"--- a legacy SQL comment\n" +
		"@@ -10,0 +11,1 @@\n" +
		"+++ increment the counter\n"
	d, err := diffscope.Parse(diff)
	if err != nil {
		t.Fatalf("Parse rejected a diff with header-shaped body lines: %v", err)
	}
	if !d.Overlaps(loc("x.sql", 11, 11)) {
		t.Error("the added line at new line 11 was not recorded")
	}
	if d.Overlaps(loc("x.sql", 5, 5)) {
		t.Error("a deleted line has no new-side range to overlap")
	}
	if !d.Overlaps(loc("x.sql", 0, 0)) {
		t.Error("whole-file location should accept the touched path")
	}
}

func TestParsePureRename(t *testing.T) {
	diff := "diff --git a/old.go b/new.go\nsimilarity index 100%\nrename from old.go\nrename to new.go\n"
	d, err := diffscope.Parse(diff)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if d.Overlaps(loc("new.go", 0, 0)) || d.Overlaps(loc("old.go", 0, 0)) {
		t.Error("a pure rename has no reviewed content and should not overlap")
	}
}

func TestParseRejectsTruncatedHunkBody(t *testing.T) {
	diff := "--- a/x.go\n+++ b/x.go\n@@ -0,0 +1,100 @@\n+only one line\n"
	if _, err := diffscope.Parse(diff); err == nil {
		t.Error("Parse accepted a truncated hunk body; want a fail-closed error")
	}
}

func TestParseGitQuotedPath(t *testing.T) {
	diff := "--- \"a/caf\\303\\251.go\"\n+++ \"b/caf\\303\\251.go\"\n@@ -0,0 +1,1 @@\n+added\n"
	d, err := diffscope.Parse(diff)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !d.Overlaps(loc("café.go", 1, 1)) {
		t.Error("a finding on the decoded non-ASCII path did not overlap")
	}
	if d.Overlaps(loc("caf\\303\\251.go", 1, 1)) {
		t.Error("the still-quoted operand should not index the diff")
	}
}

func TestParseGarbageAfterQuotedPath(t *testing.T) {
	diff := "--- \"a/x.go\"garbage\n+++ \"b/x.go\"garbage\n@@ -0,0 +1,1 @@\n+added\n"
	d, err := diffscope.Parse(diff)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if d.Overlaps(loc("x.go", 1, 1)) {
		t.Error("a finding from a malformed quoted header must not overlap")
	}
}

func TestMergeNameStatusZResolvesHeaderOnlyPaths(t *testing.T) {
	d, err := diffscope.Parse(fixtureDiff)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	nameStatus := "M\x00daemon/main.go\x00" +
		"D\x00daemon/old.go\x00" +
		"M\x00bin.dat\x00" +
		"D\x00empty-del.txt\x00" +
		"A\x00empty-add.txt\x00" +
		"M\x00mode.sh\x00"
	if err := d.MergeNameStatusZ(nameStatus); err != nil {
		t.Fatalf("MergeNameStatusZ: %v", err)
	}
	cases := []struct {
		name string
		loc  *domain.FindingLocation
		want bool
	}{
		{"content range survives the merge", loc("daemon/main.go", 12, 12), true},
		{"parsed deleted path rejects a concrete line", loc("daemon/old.go", 2, 2), false},
		{"binary change whole-file now resolves", loc("bin.dat", 0, 0), true},
		{"binary change rejects a concrete line", loc("bin.dat", 1, 1), false},
		{"untouched path stays absent", loc("untouched.txt", 0, 0), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := d.Overlaps(tc.loc); got != tc.want {
				t.Errorf("Overlaps(%+v) = %v, want %v", tc.loc, got, tc.want)
			}
		})
	}
}

func TestMergeNameStatusZMalformed(t *testing.T) {
	cases := []struct {
		name       string
		nameStatus string
	}{
		{"status with no path", "M\x00a\x00D"},
		{"lone status", "M"},
		{"empty path field", "M\x00a\x00D\x00\x00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := diffscope.Parse("")
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if err := d.MergeNameStatusZ(tc.nameStatus); err == nil {
				t.Errorf("MergeNameStatusZ(%q) = nil error, want error", tc.nameStatus)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name string
		diff string
	}{
		{"malformed hunk header", "--- a/x.go\n+++ b/x.go\n@@ nonsense @@\n"},
		{"hunk before any file header", "@@ -1,0 +1,1 @@\n+a\n"},
		{"file header names no path", "--- /dev/null\n+++ /dev/null\n"},
		{"context line rejected in a -U0 diff", "--- a/x.go\n+++ b/x.go\n@@ -1,2 +1,2 @@\n context1\n-old2\n+new2\n"},
		{"context line past an exhausted side", "--- a/x.go\n+++ b/x.go\n@@ -0,0 +1,2 @@\n+added\n unchanged\n"},
		{"removed line past an exhausted side", "--- a/x.go\n+++ b/x.go\n@@ -0,0 +1,2 @@\n+added\n-gone\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := diffscope.Parse(tc.diff); err == nil {
				t.Errorf("Parse(%q) = nil error, want error", tc.diff)
			}
		})
	}
}
