package publish

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	settingPlatformWorkflows     = "platform_workflows"
	settingEnvironmentProtection = "environment_protection"
	settingSelfHostedRunners     = "self_hosted_runners"
	settingRequiredWorkflows     = "required_workflows"
	requiredWorkflowsRuleType    = "workflows"
	disabledRulesetEnforcement   = "disabled"
	dynamicWorkflowActive        = "active"
)

type reviewedSettings struct {
	DynamicWorkflows []auditDynamicWorkflow `json:"dynamic_workflows"`
	Environments     []json.RawMessage      `json:"environments"`
	Runners          []auditRunner          `json:"runners"`
	Rulesets         json.RawMessage        `json:"rulesets"`
}

type reviewedEvidenceLookup func(domain.Digest) (domain.WorkflowAuditEvidence, bool, error)

func evaluateReviewedSettings(
	profile domain.AutomationTrustProfile, audit domain.WorkflowAudit, lookup reviewedEvidenceLookup,
) error {
	if audit.Evidence == nil {
		return fmt.Errorf("fresh workflow audit for %s carries no evidence: %w", audit.Repo, ErrTrustProfileDrift)
	}
	if lookup == nil {
		return fmt.Errorf("no reviewed workflow audit evidence source for %s: %w", profile.Repo, ErrTrustProfileDrift)
	}
	reviewedEvidence, found, err := lookup(profile.WorkflowAuditDigest)
	if err != nil {
		return fmt.Errorf("read reviewed workflow audit evidence for %s: %w", profile.Repo, err)
	}
	if !found {
		return fmt.Errorf("reviewed workflow audit evidence %s for %s is missing: %w",
			profile.WorkflowAuditDigest, profile.Repo, ErrTrustProfileDrift)
	}
	if err := reviewedEvidence.ValidateBinding(profile.Repo, profile.WorkflowAuditDigest); err != nil {
		return fmt.Errorf("reviewed workflow audit evidence for %s: %w", profile.Repo, withDrift(err))
	}
	reviewed, err := decodeReviewedSettings(reviewedEvidence)
	if err != nil {
		return fmt.Errorf("reviewed workflow audit evidence for %s: %w", profile.Repo, withDrift(err))
	}
	observed, err := decodeReviewedSettings(*audit.Evidence)
	if err != nil {
		return fmt.Errorf("fresh workflow audit evidence for %s: %w", audit.Repo, withDrift(err))
	}
	if workflow, crossed := newlyActiveDynamicWorkflow(reviewed.DynamicWorkflows, observed.DynamicWorkflows); crossed {
		return &domain.TrustDriftError{
			Axis: settingPlatformWorkflows, Setting: settingPlatformWorkflows,
			Approved: "not active", Observed: workflow + " active",
		}
	}
	rule, crossed, err := unreviewedRequiredWorkflowRule(reviewed.Rulesets, observed.Rulesets)
	if err != nil {
		return fmt.Errorf("compare required workflows for %s: %w", audit.Repo, withDrift(err))
	}
	if crossed {
		return &domain.TrustDriftError{
			Axis: settingRequiredWorkflows, Setting: settingRequiredWorkflows,
			Approved: "reviewed required workflows", Observed: rule,
		}
	}
	if profile.AllowEnvironmentSecrets {
		change, crossed, err := environmentChange(reviewed.Environments, observed.Environments)
		if err != nil {
			return fmt.Errorf("compare environments for %s: %w", audit.Repo, withDrift(err))
		}
		if crossed {
			return &domain.TrustDriftError{
				Axis: string(domain.PrivilegeAxisEnvironmentSecrets), Setting: settingEnvironmentProtection,
				Approved: "reviewed environments", Observed: change,
			}
		}
	}
	if profile.AllowSelfHostedCI {
		if runner, crossed := unreviewedRunner(reviewed.Runners, observed.Runners); crossed {
			return &domain.TrustDriftError{
				Axis: string(domain.PrivilegeAxisSelfHostedRunners), Setting: settingSelfHostedRunners,
				Approved: "reviewed runners", Observed: runner,
			}
		}
	}
	return nil
}

func withDrift(err error) error {
	return fmt.Errorf("%w: %w", err, ErrTrustProfileDrift)
}

func decodeReviewedSettings(evidence domain.WorkflowAuditEvidence) (reviewedSettings, error) {
	var settings reviewedSettings
	if err := strictjson.DecodeAllowingUnknownFields(
		evidence.Bytes(), &settings, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return reviewedSettings{}, err
	}
	return settings, nil
}

func newlyActiveDynamicWorkflow(reviewed, observed []auditDynamicWorkflow) (string, bool) {
	active := make(map[string]bool, len(reviewed))
	for _, workflow := range reviewed {
		if workflow.State == dynamicWorkflowActive {
			active[workflow.Path] = true
		}
	}
	for _, workflow := range observed {
		if workflow.State == dynamicWorkflowActive && !active[workflow.Path] {
			return workflow.Path, true
		}
	}
	return "", false
}

func environmentChange(reviewed, observed []json.RawMessage) (string, bool, error) {
	approved, err := environmentsByName(reviewed)
	if err != nil {
		return "", false, err
	}
	current, err := environmentsByName(observed)
	if err != nil {
		return "", false, err
	}
	names := make([]string, 0, len(approved)+len(current))
	for name := range approved {
		names = append(names, name)
	}
	for name := range current {
		if _, ok := approved[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		before, wasReviewed := approved[name]
		after, isPresent := current[name]
		switch {
		case !wasReviewed:
			return name + " added", true, nil
		case !isPresent:
			return name + " removed", true, nil
		case !bytes.Equal(before, after):
			return name + " changed", true, nil
		}
	}
	return "", false, nil
}

func environmentsByName(environments []json.RawMessage) (map[string]json.RawMessage, error) {
	byName := make(map[string]json.RawMessage, len(environments))
	for _, raw := range environments {
		var named struct {
			Name string `json:"name"`
		}
		if err := strictjson.DecodeAllowingUnknownFields(
			raw, &named, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
		); err != nil {
			return nil, err
		}
		if named.Name == "" {
			return nil, errors.New("environment without a name")
		}
		if _, duplicate := byName[named.Name]; duplicate {
			return nil, fmt.Errorf("duplicate environment %q", named.Name)
		}
		byName[named.Name] = raw
	}
	return byName, nil
}

func unreviewedRunner(reviewed, observed []auditRunner) (string, bool) {
	known := make(map[string]bool, len(reviewed))
	for _, runner := range reviewed {
		known[runnerKey(runner)] = true
	}
	for _, runner := range observed {
		if !known[runnerKey(runner)] {
			return runnerKey(runner), true
		}
	}
	return "", false
}

func runnerKey(runner auditRunner) string {
	labels := slices.Clone(runner.Labels)
	slices.Sort(labels)
	return runner.Name + " [" + strings.Join(labels, ",") + "]"
}

func unreviewedRequiredWorkflowRule(reviewed, observed json.RawMessage) (string, bool, error) {
	reviewedRules, err := requiredWorkflowRules(reviewed)
	if err != nil {
		return "", false, err
	}
	observedRules, err := requiredWorkflowRules(observed)
	if err != nil {
		return "", false, err
	}
	for _, rule := range observedRules {
		if !slices.Contains(reviewedRules, rule) {
			return rule, true, nil
		}
	}
	return "", false, nil
}

func requiredWorkflowRules(rulesets json.RawMessage) ([]string, error) {
	trimmed := bytes.TrimSpace(rulesets)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, nil
	}
	var parsed []struct {
		Enforcement string            `json:"enforcement"`
		Target      string            `json:"target"`
		Conditions  json.RawMessage   `json:"conditions"`
		Rules       []json.RawMessage `json:"rules"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		trimmed, &parsed, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return nil, err
	}
	var rules []string
	for _, ruleset := range parsed {
		if ruleset.Enforcement == disabledRulesetEnforcement {
			continue
		}
		for _, raw := range ruleset.Rules {
			var rule struct {
				Type string `json:"type"`
			}
			if err := strictjson.DecodeAllowingUnknownFields(
				raw, &rule, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
			); err != nil {
				return nil, err
			}
			if rule.Type != requiredWorkflowsRuleType {
				continue
			}
			key, err := json.Marshal(struct {
				Enforcement string          `json:"enforcement"`
				Target      string          `json:"target"`
				Conditions  json.RawMessage `json:"conditions,omitempty"`
				Rule        json.RawMessage `json:"rule"`
			}{ruleset.Enforcement, ruleset.Target, ruleset.Conditions, raw})
			if err != nil {
				return nil, err
			}
			rules = append(rules, string(key))
		}
	}
	return rules, nil
}
