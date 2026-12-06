package projectimage_test

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
)

func TestResolvePreparationNamesTheMismatchItRefuses(t *testing.T) {
	t.Parallel()
	const (
		repo   = "freeside-ai/candidate"
		repoID = 42
	)
	agentImage := domain.ImageRef("ghcr.io/x/agent@sha256:" + strings.Repeat("a", 64))
	record := func(t *testing.T, repository string, repositoryID int64, prepare []string) domain.ProjectImage {
		t.Helper()
		image, err := domain.NewProjectImage(domain.ProjectImageInput{
			Repository: repository, RepositoryID: repositoryID, CommitSHA: strings.Repeat("d", 40),
			RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("c", 64)),
			PreparationCommand: prepare,
			BaseImageRef:       domain.ImageRef("example.test/base@sha256:" + strings.Repeat("b", 64)),
			ImageRef:           agentImage,
		})
		if err != nil {
			t.Fatal(err)
		}
		return image
	}
	fixed := []string{projectimage.PreparationPath}
	for _, test := range []struct {
		name  string
		image domain.ProjectImage
		found bool
		names []string
	}{
		{"absent record", domain.ProjectImage{}, false, []string{string(agentImage)}},
		{
			"repository mismatch", record(t, "freeside-ai/other", repoID, fixed), true,
			[]string{"freeside-ai/other", repo},
		},
		{"repository id mismatch", record(t, repo, 7, fixed), true, []string{"7", "42"}},
		{
			"preparation command mismatch", record(t, repo, repoID, []string{"/opt/other-prepare"}), true,
			[]string{"/opt/other-prepare", projectimage.PreparationPath},
		},
	} {
		_, err := projectimage.ResolvePreparation(test.image, test.found, agentImage, repo, repoID)
		if err == nil {
			t.Fatalf("%s: ResolvePreparation admitted the record", test.name)
		}
		for _, name := range test.names {
			if !strings.Contains(err.Error(), name) {
				t.Fatalf("%s: error %q does not name %q", test.name, err, name)
			}
		}
	}
}
