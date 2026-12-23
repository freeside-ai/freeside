package daemoncompose

import (
	"slices"
	"strings"
	"testing"
)

func TestStartTipWatchesReadEachRepositoryOnce(t *testing.T) {
	t.Parallel()
	served := []ServedProject{
		{ProjectID: "project-a", Repo: "owner/a", RepositoryID: 1, BaseRef: "main"},
		{ProjectID: "project-b", Repo: "owner/b", RepositoryID: 2, BaseRef: "trunk"},
		{ProjectID: "project-a2", Repo: "owner/a", RepositoryID: 1, BaseRef: "main"},
	}
	want := []repositoryTipWatch{
		{Repo: "owner/a", RepositoryID: 1, Branch: "main"}, {Repo: "owner/b", RepositoryID: 2, Branch: "trunk"},
	}
	if watches, err := startTipWatches(served); err != nil || !slices.Equal(watches, want) {
		t.Fatalf("watches = %+v, %v; want %+v", watches, err, want)
	}
	served[2].BaseRef = "dev"
	if _, err := startTipWatches(served); err == nil || !strings.Contains(err.Error(), "owner/a@dev") {
		t.Fatalf("one repository served on two branches = %v, want a refusal naming them", err)
	}
}
