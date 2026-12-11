package main

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type manualSubmissionConfig struct {
	Version  int                       `json:"version"`
	Projects []manualSubmissionProject `json:"projects"`
}

type manualSubmissionProject struct {
	ProjectID    domain.ProjectID              `json:"project_id"`
	PolicyKeys   []domain.PolicyKey            `json:"policy_keys"`
	CommitAuthor engine.ProductionCommitAuthor `json:"commit_author"`
}

func loadManualSubmissionConfig(path string) (func(domain.ProjectID) (engine.ManualInitiator, bool), error) {
	projects, err := readManualSubmissionProjects(path, nil)
	if err != nil {
		return nil, err
	}
	return daemoncompose.ManualInitiatorLookup(projects), nil
}

func readManualSubmissionProjects(
	path string, logger *slog.Logger,
) (map[domain.ProjectID]engine.ManualInitiator, error) {
	projects := make(map[domain.ProjectID]engine.ManualInitiator)
	if path != "" {
		file, err := readSubmissionFile(path)
		if err != nil {
			return nil, fmt.Errorf("manual submission config: %w", err)
		}
		if err := strictjson.RejectDuplicateJSONKeys(file.body); err != nil {
			return nil, fmt.Errorf("manual submission config: %w", err)
		}
		var cfg manualSubmissionConfig
		if err := strictjson.Decode(file.body, &cfg, strictjson.RejectInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes)); err != nil {
			return nil, fmt.Errorf("manual submission config: %w", err)
		}
		if cfg.Version != 1 || cfg.Projects == nil {
			return nil, fmt.Errorf("manual submission config requires version 1 and a projects array")
		}
		for index, project := range cfg.Projects {
			if strings.TrimSpace(string(project.ProjectID)) == "" {
				return nil, fmt.Errorf("manual submission config project %d requires project_id", index)
			}
			if _, exists := projects[project.ProjectID]; exists {
				return nil, fmt.Errorf("manual submission config repeats project_id %q", project.ProjectID)
			}
			keys := domain.WithoutWorkflowPolicyKeys(project.PolicyKeys)
			if logger != nil {
				for _, key := range project.PolicyKeys {
					if domain.IsWorkflowPolicyKey(key.Key) {
						logger.Warn("manual submission config sets a key the Workflow settings pane owns; ignoring it, set it in the Workflow pane instead",
							"project", project.ProjectID, "key", key.Key, "value", key.Value)
					}
				}
			}
			policy, err := domain.NewResolvedPolicy("manual-submission-config", keys)
			if err != nil {
				return nil, fmt.Errorf("manual submission config project %d policy: %w", index, err)
			}
			if err := engine.SubmittedPathBoundary(policy); err != nil {
				return nil, fmt.Errorf("manual submission config project %d: %w", index, err)
			}
			if err := engine.SubmittedEgressPolicy(policy); err != nil {
				return nil, fmt.Errorf("manual submission config project %d: %w", index, err)
			}
			if _, err := specify.ParsePolicy(policy); err != nil {
				return nil, fmt.Errorf("manual submission config project %d: %w", index, err)
			}
			if _, err := runnerio.ResolveLaunchSizes(policy.Keys, runnerio.LaunchBound{}); err != nil {
				return nil, fmt.Errorf("manual submission config project %d: %w", index, err)
			}
			if err := project.CommitAuthor.Validate(); err != nil {
				return nil, fmt.Errorf("manual submission config project %d author: %w", index, err)
			}
			projects[project.ProjectID] = engine.ManualInitiator{PolicyKeys: policy.Keys, CommitAuthor: project.CommitAuthor}
		}
	}
	return projects, nil
}
