package daemoncompose

import "fmt"

func startTipWatches(served []ServedProject) ([]repositoryTipWatch, error) {
	var watches []repositoryTipWatch
	index := map[int64]int{}
	for _, project := range served {
		watch := repositoryTipWatch{Repo: project.Repo, RepositoryID: project.RepositoryID, Branch: project.BaseRef}
		at, seen := index[project.RepositoryID]
		if !seen {
			index[project.RepositoryID] = len(watches)
			watches = append(watches, watch)
			continue
		}
		if watches[at] != watch {
			return nil, fmt.Errorf("repository %d is served as %s@%s and %s@%s; one repository has one branch",
				project.RepositoryID, watches[at].Repo, watches[at].Branch, watch.Repo, watch.Branch)
		}
	}
	return watches, nil
}
