package verify

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type NotApplicableProof struct {
	RuleDigest    domain.Digest `json:"rule_digest"`
	ChangesDigest domain.Digest `json:"changes_digest"`
}

func (p NotApplicableProof) valid() bool {
	return contentaddr.Valid(string(p.RuleDigest)) && contentaddr.Valid(string(p.ChangesDigest))
}

const (
	ruleEncodingV1    = "freeside-recipe-rule-v1"
	changesEncodingV1 = "freeside-recipe-changes-v1"
)

func (r Recipe) Skips(changes []importer.Change) []*NotApplicableProof {
	proofs := make([]*NotApplicableProof, len(r.Commands))
	paths, readable := changedPaths(changes)
	folded := foldedPaths(paths)
	if !readable || len(paths) == 0 || anyMatch(paths, folded, r.RunAllOn) {
		return proofs
	}
	var changesDigest domain.Digest
	for i, cmd := range r.Commands {
		if cmd.Paths == nil || anyMatch(paths, folded, cmd.Paths) {
			continue
		}
		if changesDigest == "" {
			changesDigest = encodingDigest(changesEncodingV1, paths)
		}
		proofs[i] = &NotApplicableProof{
			RuleDigest: encodingDigest(ruleEncodingV1, struct {
				Paths    []string `json:"paths"`
				RunAllOn []string `json:"run_all_on"`
			}{cmd.Paths, r.RunAllOn}),
			ChangesDigest: changesDigest,
		}
	}
	return proofs
}

func (r Recipe) RunsClass(class ExecutionClass, changes []importer.Change) bool {
	skips := r.Skips(changes)
	for i, cmd := range r.Commands {
		if cmd.Class == class && skips[i] == nil {
			return true
		}
	}
	return false
}

func changedPaths(changes []importer.Change) ([]string, bool) {
	paths := make([]string, 0, len(changes))
	for _, c := range changes {
		if c.PathHex != "" || c.Path == "" || !utf8.ValidString(c.Path) {
			return nil, false
		}
		paths = append(paths, c.Path)
	}
	slices.Sort(paths)
	return slices.Compact(paths), true
}

func foldedPaths(paths []string) []string {
	folded := make([]string, len(paths))
	for i, p := range paths {
		folded[i] = pathfold.FoldPath(pathfold.NormalizeAliases(p))
	}
	return folded
}

func anyMatch(paths, folded, rules []string) bool {
	for _, rule := range rules {
		foldedRule := pathfold.FoldPath(rule)
		for i, p := range paths {
			if ruleMatches(rule, p) || ruleMatches(foldedRule, folded[i]) {
				return true
			}
		}
	}
	return false
}

func ruleMatches(rule, p string) bool {
	return p == rule || (strings.HasSuffix(rule, "/") && strings.HasPrefix(p, rule))
}

func encodingDigest(version string, v any) domain.Digest {
	body, err := json.Marshal(struct {
		Version string `json:"version"`
		Value   any    `json:"value"`
	}{version, v})
	if err != nil {
		panic("verify: encode proof: " + err.Error())
	}
	return domain.Digest(contentaddr.Sum(body))
}
