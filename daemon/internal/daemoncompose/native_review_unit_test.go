package daemoncompose

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestNativeReviewBadge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body string
		want string
	}{
		{"**<sub><sub>![P2 Badge](https://img.shields.io/badge/P2-yellow?style=flat)</sub></sub>  Avoid losing native observations after write failures", "P2"},
		{"**<sub><sub>![P1 Badge](https://img.shields.io/badge/P1-red?style=flat)</sub></sub>  Blocking", "P1"},
		{"**<sub><sub>![P0 Badge](https://img.shields.io/badge/P0-darkred?style=flat)</sub></sub>  Critical", "P0"},
		{"<sub>![P3 Badge](https://img.shields.io/badge/P3-blue?style=flat)</sub> optional nit", "P3"},
		{"![P2 Badge](https://img.shields.io/badge/P2-yellow)", "P2"},
		{"**<sub><sub>![P4 Badge](https://img.shields.io/badge/P4-grey)</sub></sub>  out of range", ""},
		{"prose then an unrelated ![image](x) with no badge", ""},
		{"P1: dropped error", "P1"},
		{"P2 unchecked return", "P2"},
		{"[P3] optional nit", "P3"},
		{"P0: critical, must fix", "P0"},
		{"[P0] data loss", "P0"},
		{"  **P1** blocking", "P1"},
		{"(P2) consider", "P2"},
		{"Priority: high", ""},
		{"P4: out of range", ""},
		{"Ptolemy was an astronomer", ""},
		{"no badge at all", ""},
		{"", ""},
		{"P", ""},
	} {
		if got := nativeReviewBadge(tc.body); got != tc.want {
			t.Errorf("nativeReviewBadge(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestNativeFindingLocationMapping(t *testing.T) {
	t.Parallel()
	when := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	lined := nativeFinding(publish.PullReviewComment{
		ID: 1, Path: "daemon/main.go", Line: 42, Body: "P1: dropped error", CreatedAt: when,
	}, "run-1")
	if lined.Severity != "P1" || lined.Location == nil ||
		lined.Location.Path != "daemon/main.go" || lined.Location.StartLine != 42 || lined.Location.EndLine != 42 {
		t.Fatalf("line-bearing finding location = %#v (sev %q)", lined.Location, lined.Severity)
	}
	multiline := nativeFinding(publish.PullReviewComment{
		ID: 4, Path: "daemon/main.go", StartLine: 40, Line: 42, Body: "P2: range", CreatedAt: when,
	}, "run-1")
	if multiline.Location == nil || multiline.Location.StartLine != 40 || multiline.Location.EndLine != 42 {
		t.Fatalf("multi-line finding location = %#v", multiline.Location)
	}
	fileLevel := nativeFinding(publish.PullReviewComment{
		ID: 2, Path: "daemon/main.go", Line: 0, Body: "general note", CreatedAt: when,
	}, "run-1")
	if fileLevel.Location == nil || fileLevel.Location.Path != "daemon/main.go" ||
		fileLevel.Location.StartLine != 0 || fileLevel.Location.EndLine != 0 {
		t.Fatalf("file-level finding location = %#v", fileLevel.Location)
	}
	pathless := nativeFinding(publish.PullReviewComment{
		ID: 3, Path: "", Line: 0, Body: "no path", CreatedAt: when,
	}, "run-1")
	if pathless.Location != nil {
		t.Fatalf("pathless finding location = %#v, want nil", pathless.Location)
	}
	for _, f := range []domain.Finding{lined, multiline, fileLevel, pathless} {
		if err := f.Validate(); err != nil {
			t.Errorf("native finding %s invalid: %v", f.ID, err)
		}
	}
}

func TestBoundedNativeText(t *testing.T) {
	t.Parallel()
	got := boundedNativeText("ok\xffbad")
	if !utf8.ValidString(got) {
		t.Errorf("boundedNativeText left invalid UTF-8: %q", got)
	}

	oversized := strings.Repeat("a", domain.MaxNativeReviewTextBytes+100)
	bounded := boundedNativeText(oversized)
	if len(bounded) > domain.MaxNativeReviewTextBytes {
		t.Errorf("boundedNativeText did not cap: %d bytes", len(bounded))
	}
	if !utf8.ValidString(bounded) {
		t.Error("boundedNativeText produced invalid UTF-8 after truncation")
	}
}

func TestNativeReviewFindingsKeepOneOrderWhateverTheForgeReturns(t *testing.T) {
	t.Parallel()
	when := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	binding := domain.ReadyItemPRBinding{
		RunID: "run-1", Repo: "owner/repo", RepositoryID: 424242, PRNumber: 450,
		BaseRef: "main", HeadSHA: "cafed00d", RecordedAt: when.Add(-time.Minute),
	}
	reviewers := map[string]bool{"codex": true}
	comment := func(id int64, line int) publish.PullReviewComment {
		return publish.PullReviewComment{
			ID: id, ReviewID: 900, AuthorLogin: "codex", Path: "daemon/main.go", Line: line,
			Body: "P2: finding", CreatedAt: when,
		}
	}
	build := func(comments ...publish.PullReviewComment) []domain.Finding {
		t.Helper()
		obs := publish.PullReviewObservation{
			Reviews: []publish.PullReview{{
				ID: 900, AuthorLogin: "codex", State: "COMMENTED", CommitID: "cafed00d", SubmittedAt: when,
			}},
			Comments: comments,
		}
		built := buildNativeReviewObservations(obs, binding, reviewers, when)
		if len(built) != 1 {
			t.Fatalf("built %d observations, want the one review", len(built))
		}
		return built[0].Findings
	}

	ascending := build(comment(10, 7), comment(20, 9))
	descending := build(comment(20, 9), comment(10, 7))
	if len(ascending) != 2 || len(descending) != 2 {
		t.Fatalf("findings = %d and %d, want 2 each", len(ascending), len(descending))
	}
	for i := range ascending {
		if ascending[i].ID != descending[i].ID {
			t.Fatalf("finding %d = %s in one order and %s in the other", i, ascending[i].ID, descending[i].ID)
		}
	}
}

func TestNativeReviewBadgeScansOnlyTheBodyPrefix(t *testing.T) {
	t.Parallel()
	badge := "![P1 Badge](https://img.shields.io/badge/P1-red?style=flat)"
	if got := nativeReviewBadge("x" + badge); got != "P1" {
		t.Fatalf("badge inside the prefix = %q, want P1", got)
	}
	late := strings.Repeat("x", nativeReviewBadgePrefixBytes) + badge
	if got := nativeReviewBadge(late); got != "" {
		t.Fatalf("badge past the %d-byte prefix = %q, want none", nativeReviewBadgePrefixBytes, got)
	}
}
