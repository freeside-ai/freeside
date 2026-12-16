package publish

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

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

func pushReachesBranches(on yaml.Node) bool {
	return pushReaches(on, func(string) bool { return false })
}

func pushReachesBranchOtherThan(on yaml.Node, branch string) bool {
	return pushReaches(on, func(name string) bool { return name != branch })
}

func pushReaches(on yaml.Node, literalReaches func(string) bool) bool {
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
			entryReaches := func(entry *yaml.Node) bool { return branchFilterReaches(entry, literalReaches) }
			return entryReaches(branches) || slices.ContainsFunc(branches.Content, entryReaches)
		}
		if filters["branches-ignore"] != nil {
			return true
		}
		return filters["tags"] == nil && filters["tags-ignore"] == nil
	}
	return true
}

func branchFilterReaches(entry *yaml.Node, literalReaches func(string) bool) bool {
	entry = resolveAlias(entry)
	if entry.Kind != yaml.ScalarNode || strings.HasPrefix(entry.Value, "!") {
		return false
	}
	return strings.ContainsAny(entry.Value, "*?+[") || literalReaches(entry.Value)
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

func protectionRequiresCheck(protection any) bool {
	row, _ := protection.(map[string]any)
	required, _ := row["required_status_checks"].(map[string]any)
	contexts, _ := required["contexts"].([]any)
	checks, _ := required["checks"].([]any)
	return len(contexts) > 0 || len(checks) > 0
}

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
