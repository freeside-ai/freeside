//go:build darwin && cgo

package cordon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func hostReview(t *testing.T, id string, prompt string) ReviewRequest {
	t.Helper()
	token, err := runnerio.NewSetupToken([]byte(fixtureToken))
	if err != nil {
		t.Fatal(err)
	}
	return ReviewRequest{
		Class: domain.BackendCordonedHostProcess, RunID: id, Repository: "owner/repo", BaseRef: "main",
		HeadSHA: "0123456789abcdef0123456789abcdef01234567", Prompt: []byte(prompt),
		Instructions: []byte("# Review instructions\n"), Args: []string{fakeAgentArg, "probe"},
		Token: token, Checkout: moduleSeeder{}, Configuration: "sha256:claude-review-configuration",
	}
}

func TestHostReviewReadsItsCheckoutAndChangesNone(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	b := f.backend(t)
	l := layoutFor(f.cfg.RunsRoot, "review")
	main := filepath.Join(l.checkout, "main.go")
	probes := []string{
		probeLine("allow", "read", main),
		probeLine("allow", "read", l.instructions),
		probeLine("deny", "append", main),
		probeLine("deny", "chmod", main),
		probeLine("deny", "write", filepath.Join(l.checkout, "planted")),
		probeLine("deny", "remove", main),
		probeLine("deny", "rename", main, filepath.Join(l.checkout, "moved")),
		probeLine("deny", "rename", main, filepath.Join(l.runRoot, "moved")),
		probeLine("deny", "rename", l.checkout, filepath.Join(l.runRoot, "checkout-moved")),
		probeLine("deny", "link", main, filepath.Join(l.runRoot, "linked")),
		probeLine("allow", "write", filepath.Join(l.tmp, "scratch")),
	}
	req := hostReview(t, "review", strings.Join(probes, ""))
	got, err := b.Review(t.Context(), req)
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if got.Configuration != req.Configuration {
		t.Fatalf("Review Configuration = %q, want %q", got.Configuration, req.Configuration)
	}
	transcript, err := os.ReadFile(got.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	ok := 0
	for line := range strings.SplitSeq(strings.TrimSpace(string(transcript)), "\n") {
		if strings.HasPrefix(line, "ok ") {
			ok++
			continue
		}
		t.Errorf("probe: %s", line)
	}
	if ok != len(probes) || got.EndedBy != EndedByExited || got.ExitCode != 0 {
		t.Fatalf("%d of %d probes ok, ended %s with %d:\n%s", ok, len(probes), got.EndedBy, got.ExitCode, transcript)
	}
	entries, err := os.ReadDir(l.checkout)
	if err != nil || len(entries) != 2 {
		t.Fatalf("the checkout after the review holds %d entries, %v; want go.mod and main.go", len(entries), err)
	}
	recovered, err := b.RecoverReview(t.Context(), "review")
	if err != nil || recovered.EndedBy != EndedByExited || recovered.ExitCode != 0 || recovered.Configuration != req.Configuration {
		t.Fatalf("RecoverReview = %+v, %v; want the recorded clean end with configuration %q", recovered, err, req.Configuration)
	}
	if _, err := b.Export(t.Context(), exportRequest("review")); err == nil {
		t.Fatal("Export of a review succeeded, want it refused")
	}
}
