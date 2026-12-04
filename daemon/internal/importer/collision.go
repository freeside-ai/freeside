package importer

import (
	"sort"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

func detectCollisions(changes []plannedChange, base map[string]treeEntry) []Finding {
	deleted := make(map[string]bool)
	for _, c := range changes {
		if c.kind == ChangeDeleted {
			deleted[c.path] = true
		}
	}
	post := make([]string, 0, len(base)+len(changes))
	seen := make(map[string]bool, len(base)+len(changes))
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			post = append(post, p)
		}
	}
	for p := range base {
		if !deleted[p] {
			add(p)
		}
	}
	for _, c := range changes {
		if c.kind != ChangeDeleted {
			add(c.path)
		}
	}
	sort.Strings(post)

	fileOwner := make(map[string][]string, len(post))
	for _, p := range post {
		key := pathfold.FoldPath(p)
		lst := fileOwner[key]
		if len(lst) < 2 && (len(lst) == 0 || lst[0] != p) {
			fileOwner[key] = append(lst, p)
		}
	}
	sortedLeaves := make([]string, 0, len(fileOwner))
	for k := range fileOwner {
		sortedLeaves = append(sortedLeaves, k)
	}
	sort.Strings(sortedLeaves)

	otherOwner := func(key, self string) (string, bool) {
		for _, o := range fileOwner[key] {
			if o != self {
				return o, true
			}
		}
		return "", false
	}

	var findings []Finding
	for _, c := range changes {
		if c.kind != ChangeAdded || c.mode == "" {
			continue
		}
		comps := strings.Split(pathfold.FoldPath(c.path), "/")
		key := strings.Join(comps, "/")
		partner, ok := otherOwner(key, c.path)
		for i := 1; !ok && i < len(comps); i++ {
			partner, ok = otherOwner(strings.Join(comps[:i], "/"), c.path)
		}
		if !ok {
			prefix := key + "/"
			if i := sort.SearchStrings(sortedLeaves, prefix); i < len(sortedLeaves) && strings.HasPrefix(sortedLeaves[i], prefix) {
				partner, ok = leafPartner(fileOwner[sortedLeaves[i]], c.path)
			}
		}
		if ok {
			findings = append(findings, Finding{
				Path:   c.path,
				Kind:   FindingPathCollision,
				Detail: "collides with " + partner + " under case/normalization folding",
			})
		}
	}
	return findings
}

func leafPartner(owners []string, self string) (string, bool) {
	for _, o := range owners {
		if o != self {
			return o, true
		}
	}
	return "", false
}

func CheckoutFoldComponent(component string) string {
	return pathfold.FoldComponent(component)
}
