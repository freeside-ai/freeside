package runnerio

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func testInputs(pairs ...string) []InputFile {
	var files []InputFile
	for i := 0; i+1 < len(pairs); i += 2 {
		body := []byte(pairs[i+1])
		sum := sha256.Sum256(body)
		digest := domain.Digest(contentaddr.Format(sum[:]))
		files = append(files, InputFile{Name: domain.TaskAttachmentName(pairs[i]), Digest: digest, SizeBytes: int64(len(body))})
	}
	return files
}

func TestInputManifestValidation(t *testing.T) {
	t.Parallel()
	plain := testHandoffSpec()
	body, err := json.Marshal(plain)
	if err != nil || bytes.Contains(body, []byte("Inputs")) {
		t.Fatal("handoff without inputs acquired an inputs field, changing its spec digest")
	}
	valid := testInputs("task/A.png", "a", "task/a.png", "b")
	seeded := testHandoffSpec()
	seeded.Seed = WorkspaceSeed{
		Mode:      SeedBaseCheckout,
		SourceDir: "/trusted/base",
		Base:      testBaseRevision(),
	}
	withPrompt := func(files []InputFile) HandoffSpec {
		hs := seeded
		hs.Agent.LaunchState = LaunchStateClaudeClean
		hs.Agent.PromptFile = NewPromptFile([]byte("prompt"))
		hs.Agent.Inputs = files
		return hs
	}
	if err := withPrompt(valid).Validate(); err != nil {
		t.Fatalf("case-distinct names refused: %v", err)
	}
	stateFree := withPrompt(valid)
	stateFree.Agent.LaunchState = ""
	stateFree.Agent.PromptFile = nil
	noPrompt := withPrompt(valid)
	noPrompt.Agent.PromptFile = nil
	many := make([]InputFile, domain.MaxTaskAttachments+1)
	for i := range many {
		many[i] = valid[0]
		many[i].Name = domain.TaskAttachmentName(fmt.Sprintf("task/%d", i))
	}
	big := slices.Clone(valid)
	big[0].SizeBytes = domain.MaxTaskAttachmentsTotalBytes
	cases := map[string]HandoffSpec{
		"state_free":    stateFree,
		"no_prompt":     noPrompt,
		"absolute":      withPrompt([]InputFile{{Name: "/etc/passwd", Digest: valid[0].Digest, SizeBytes: 1}}),
		"parent":        withPrompt([]InputFile{{Name: "task/../x", Digest: valid[0].Digest, SizeBytes: 1}}),
		"control":       withPrompt([]InputFile{{Name: "task/a\nb", Digest: valid[0].Digest, SizeBytes: 1}}),
		"duplicate":     withPrompt([]InputFile{valid[0], valid[0]}),
		"file_and_dir":  withPrompt([]InputFile{{Name: "task", Digest: valid[0].Digest, SizeBytes: 1}, valid[0]}),
		"bad_digest":    withPrompt([]InputFile{{Name: "task/x", Digest: "sha256:zz", SizeBytes: 1}}),
		"negative_size": withPrompt([]InputFile{{Name: "task/x", Digest: valid[0].Digest, SizeBytes: -1}}),
		"too_many":      withPrompt(many),
		"too_large":     withPrompt(big),
	}
	for name, hs := range cases {
		t.Run(name, func(t *testing.T) {
			if err := hs.Validate(); !errors.Is(err, ErrInvalidHandoffSpec) {
				t.Fatalf("invalid input manifest accepted: %v", err)
			}
		})
	}
}

func TestValidateInputFilesHoldsEveryEntryToTheFileLimitBecauseWardHasNoMediaType(t *testing.T) {
	t.Parallel()
	files := testInputs("task/shot.png", "pixels")
	files[0].SizeBytes = domain.MaxTaskAttachmentImageBytes + 1
	if err := ValidateInputFiles(files); err != nil {
		t.Fatalf("an image-named entry over the image limit but under the file limit was refused: %v", err)
	}
	files[0].SizeBytes = domain.MaxTaskAttachmentFileBytes + 1
	if err := ValidateInputFiles(files); !errors.Is(err, ErrInvalidHandoffSpec) {
		t.Fatalf("an entry over the file limit was accepted: %v", err)
	}
}
