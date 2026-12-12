package reviewjournal

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestCodexProductionReviewPromptAppliesPrecisionFirstAdmissionBar(t *testing.T) {
	t.Parallel()
	request := exec.ReviewRequest{
		BaseSHA:      strings.Repeat("a", 40),
		HeadSHA:      strings.Repeat("b", 40),
		Verification: testReviewVerificationEvidence(),
	}
	prompt := reviewPromptWithInputsAt(request, "/var/lib/freeside/inputs")
	for _, want := range []string{
		"head " + request.HeadSHA,
		"base " + request.BaseSHA,
		`"recipe_digest":"sha256:` + strings.Repeat("c", 64) + `"`,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("production review prompt omitted %q:\n%s", want, prompt)
		}
	}
	if CodexProductionReviewPromptVersion != "codex-production-review-prompt-v6" {
		t.Fatalf("prompt protocol = %q", CodexProductionReviewPromptVersion)
	}
}

func TestCodexProductionReviewPromptListsOperatorInputFiles(t *testing.T) {
	t.Parallel()
	request := exec.ReviewRequest{
		BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		Verification: testReviewVerificationEvidence(),
	}
	plain := reviewPromptWithInputsAt(request, "/var/lib/freeside/inputs")
	if plain != codexReviewPromptBody(request) || strings.Contains(plain, "Operator input files") {
		t.Fatalf("a request without inputs changed its prompt:\n%s", plain)
	}
	request.Inputs = []domain.StageInputAttachment{
		{
			Name: "task/reference.png", Digest: domain.Digest("sha256:" + strings.Repeat("1", 64)),
			MediaType: domain.TaskAttachmentMediaPNG, SizeBytes: 2048,
		},
		{
			Name: "task/handoff/notes.md", Digest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
			MediaType: domain.TaskAttachmentMediaOctetStream, SizeBytes: 512,
		},
	}
	prompt := reviewPromptWithInputsAt(request, "/var/lib/freeside/inputs")
	if !strings.HasPrefix(prompt, plain) {
		t.Fatal("the input listing did not extend the unchanged prompt")
	}
	for _, want := range []string{
		"--- Operator input files ---",
		"\n/var/lib/freeside/inputs/task/reference.png (image/png, 2048 bytes)",
		"\n/var/lib/freeside/inputs/task/handoff/notes.md (application/octet-stream, 512 bytes)",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("input listing omitted %q:\n%s", want, prompt[len(plain):])
		}
	}
	if strings.Index(prompt, "reference.png") > strings.Index(prompt, "notes.md") {
		t.Fatal("input listing lost the submitted order")
	}
}
