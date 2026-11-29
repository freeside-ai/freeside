package publish

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// pullRequestChecks reports whether the audited repository has CI that would
// check a pull request: an active workflow a pull request or a push to its
// branch starts, or a check that branch protection or a ruleset requires. It
// decides only whether the Verification section says no independent check ran
// (#3628); it grants nothing.
//
// It is a pure function of the evidence WorkflowAuditDigest addresses, so
// every audit with one digest carries one answer. A platform-managed
// (dynamic/) workflow never reaches it, and protection the plan doesn't offer
// requires nothing, so the workflows decide there.
func pullRequestChecks(sources []workflowSource, branchProtection, rulesets any) (bool, error) {
	if protectionRequiresCheck(branchProtection) || rulesetRequiresCheck(rulesets) {
		return true, nil
	}
	for _, source := range sources {
		if !source.Active {
			continue
		}
		var doc workflowDocument
		if err := decodeOneYAML(source.Content, &doc); err != nil {
			return false, fmt.Errorf("pull request checks: %s: %w", source.Path, err)
		}
		events, err := workflowEvents(doc.On)
		if err != nil {
			return false, fmt.Errorf("pull request checks: %s: %w", source.Path, err)
		}
		if events["pull_request"] || events["pull_request_target"] ||
			(events["push"] && pushReachesBranches(doc.On)) {
			return true, nil
		}
	}
	return false, nil
}

// pushReachesBranches reports whether a workflow's push trigger can start on
// a pull request's branch. A branches list of plain names names long-lived
// branches, so only a list with a pattern counts, whatever it matches: the
// answer is read once for the repository, and a project with CI must not be
// told it has none. A tag filter alone means no branch starts it. Excluding
// some branches, paths, or nothing leaves the pull request's branch in.
func pushReachesBranches(on yaml.Node) bool {
	if on.Kind != yaml.MappingNode {
		return true
	}
	for i := 0; i+1 < len(on.Content); i += 2 {
		if on.Content[i].Value != "push" {
			continue
		}
		filters := map[string]*yaml.Node{}
		push := resolveAlias(on.Content[i+1])
		if push.Kind != yaml.MappingNode {
			return true
		}
		for j := 0; j+1 < len(push.Content); j += 2 {
			filters[push.Content[j].Value] = resolveAlias(push.Content[j+1])
		}
		if branches := filters["branches"]; branches != nil {
			return branchPattern(branches) || slices.ContainsFunc(branches.Content, branchPattern)
		}
		if filters["branches-ignore"] != nil {
			return true
		}
		return filters["tags"] == nil && filters["tags-ignore"] == nil
	}
	return true
}

// branchPattern reports whether an entry of a branches list includes branches
// by a pattern: it isn't an exclusion and holds one of GitHub's wildcards.
func branchPattern(entry *yaml.Node) bool {
	name := resolveAlias(entry).Value
	return !strings.HasPrefix(name, "!") && strings.ContainsAny(name, "*?+[")
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

// protectionRequiresCheck reads GitHub's branch protection, whose required
// status checks list their names under contexts and, newer, checks.
func protectionRequiresCheck(protection any) bool {
	row, _ := protection.(map[string]any)
	required, _ := row["required_status_checks"].(map[string]any)
	contexts, _ := required["contexts"].([]any)
	checks, _ := required["checks"].([]any)
	return len(contexts) > 0 || len(checks) > 0
}

// rulesetRequiresCheck reports whether any ruleset being enforced requires a
// status check or a workflow run.
func rulesetRequiresCheck(rulesets any) bool {
	rows, _ := rulesets.([]any)
	for _, row := range rows {
		ruleset, _ := row.(map[string]any)
		if ruleset["enforcement"] != "active" {
			continue
		}
		rules, _ := ruleset["rules"].([]any)
		for _, row := range rules {
			rule, _ := row.(map[string]any)
			parameters, _ := rule["parameters"].(map[string]any)
			var required []any
			switch rule["type"] {
			case "required_status_checks":
				required, _ = parameters["required_status_checks"].([]any)
			case "workflows":
				required, _ = parameters["workflows"].([]any)
			}
			if len(required) > 0 {
				return true
			}
		}
	}
	return false
}
