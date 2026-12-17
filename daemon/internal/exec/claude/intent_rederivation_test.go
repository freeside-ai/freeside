package claude

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
)

func TestRecordedIntentsStillMatchWhatTheDriverDerives(t *testing.T) {
	t.Parallel()
	const pinned = "sha256:d21558e2d940b59a6d18b00c990754407c3ea757aa34ffe97086881b8349f70d"
	provider := claudeProvider{}
	implementation := stage.ProviderPromptInputs{
		Delivery:       launchDelivery,
		RunnerClass:    domain.BackendCordonedHostProcess,
		PromptPackage:  []byte("prompt"),
		Specification:  []byte("specification"),
		Policy:         []byte("policy"),
		PriorArtifacts: [][]byte{[]byte("first prior"), []byte("second prior")},
		Attachments: []domain.StageInputAttachment{
			{Name: "task/shot.png", MediaType: domain.TaskAttachmentMediaPNG, SizeBytes: 2048},
		},
		ProtectedPaths: []string{".github/workflows/**"},
	}
	specification := implementation
	specification.PromptPackage = []byte(textPriorPromptPackageDirective + "prompt")
	bare := implementation
	bare.PriorArtifacts, bare.Attachments, bare.ProtectedPaths = nil, nil, nil
	parts := []string{provider.RunID("invocation-1"), provider.Workspace("invocation-1")}
	for _, inputs := range []stage.ProviderPromptInputs{implementation, specification, bare} {
		prompt, err := provider.RenderPrompt(inputs)
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, prompt)
	}
	derived := strings.Join(parts, "\n=====\n")
	if got := contentaddr.Sum([]byte(derived)); got != pinned {
		t.Fatalf("derived digest = %q, want %q: a build with this change refuses the intent of a run an update kept, "+
			"so name the change in intentReaderChanges (internal/exec/stage/intent_format_test.go), update IntentFormat, "+
			"and then update this digest; derived:\n%s", got, pinned, derived)
	}
}
