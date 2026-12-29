package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	inferencefake "github.com/freeside-ai/freeside/daemon/internal/inference/fake"
)

type ScenarioJudgments struct {
	MaxCallsPerSite int
	SiteTimeout     time.Duration
	Answered        func(project domain.ProjectID, site string)
}

const scenarioAuthoredPublicationRecipe = "freeside.client-publication/v3"

var scenarioJudgmentBudget = inference.Budget{
	Window: 24 * time.Hour,
	Site: inference.Limits{
		Calls: 1_000, ComputeUnits: 1_000_000, AttentionItems: 100, Starvation: time.Hour,
	},
	Project: inference.Limits{
		Calls: 1_000, ComputeUnits: 1_000_000, AttentionItems: 100, Starvation: time.Hour,
	},
	Global: inference.Limits{
		Calls: 1_000, ComputeUnits: 1_000_000, AttentionItems: 100, Starvation: time.Hour,
	},
	MaxCallsPerRoot: 100, MaxStarvationPerRoot: time.Hour,
}

var scenarioJudgmentAnswers = map[string]string{
	inference.ClassifierSiteID:           `{"materiality":"low","confidence":"high","note":"scenario classification"}`,
	inference.AdjudicatorSiteID:          `{"entries":[]}`,
	inference.DuplicateSearchSiteID:      inferencefake.DuplicateSearchNew,
	inference.FollowUpFilingAuthorSiteID: inferencefake.FollowUpFilingAuthorDraft,
	inference.DriftAuditorSiteID:         inferencefake.DriftAuditConverged,
	inference.DiagnosticSiteID:           `{"probable_cause":"scenario","explanation":"The scenario answered this diagnostic."}`,
	inference.AttentionDiscussionSiteID:  `{"reply":"The scenario answered this discussion."}`,
	inference.TaskNamerSiteID:            `{"name":"Scenario task"}`,
	inference.PublicationAuthorExplainSiteID: `{"title":"Apply the scenario change","body":"The scenario change.",` +
		`"reviewer_notes":null,"evidence_refs":[],"outcome_summary":"The scenario change is applied."}`,
	inference.PublicationAuthorProposeSiteID: `{"resolves":false}`,
	inference.TriagerSiteID:                  `{"tier":"standard","reason":"The scenario triaged this task."}`,
}

type scenarioJudgmentDriver struct {
	projects []ScenarioProject
	outbound *ScenarioOutbound
	answered func(domain.ProjectID, string)
}

func (d scenarioJudgmentDriver) Complete(
	_ context.Context, request inference.Request, _ inference.Secret,
) (inference.Response, error) {
	answer, ok := scenarioJudgmentAnswers[request.SiteID]
	if request.SiteID == inference.IntegrationSiteID || request.SiteID == inference.CleanupSiteID {
		answer, ok = inferencefake.AutomationJudgment(request.Fields), true
	}
	if !ok {
		return inference.Response{}, fmt.Errorf("scenario has no answer for judgment site %s", request.SiteID)
	}
	project := d.attribute(request.Fields)
	if project != "" && d.outbound != nil {
		d.outbound.Before(project, OutboundProvider, request.SiteID)
	}
	if d.answered != nil {
		d.answered(project, request.SiteID)
	}
	return inference.Response{Output: []byte(answer), ComputeUnits: 1}, nil
}

func (d scenarioJudgmentDriver) attribute(fields map[string]string) domain.ProjectID {
	var found []domain.ProjectID
	for _, project := range d.projects {
		for _, value := range fields {
			if strings.Contains(value, project.Repo) || strings.Contains(value, project.Task) {
				found = append(found, project.ID)
				break
			}
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

func scenarioJudgmentSites(timeout time.Duration) []inference.Site {
	if timeout == 0 {
		return JudgmentSites(scenarioJudgmentBudget)
	}
	budget := scenarioJudgmentBudget
	budget.Site.Starvation = 1_000 * timeout
	budget.Project.Starvation = 1_000 * timeout
	budget.Global.Starvation = 1_000 * timeout
	budget.MaxStarvationPerRoot = 100 * timeout
	sites := JudgmentSites(budget)
	for i := range sites {
		sites[i].Timeout = timeout
	}
	return sites
}

func composeScenarioJudgments(dir string, logger *slog.Logger, sc Scenario) (*inference.Client, error) {
	sites := scenarioJudgmentSites(sc.Judgments.SiteTimeout)
	advisoryStore, err := openAdvisoryStore(dir, sites)
	if err != nil {
		return nil, fmt.Errorf("scenario advisory store: %w", err)
	}
	driver := scenarioJudgmentDriver{projects: sc.Projects(), outbound: sc.Outbound, answered: sc.Judgments.Answered}
	client, err := inference.New(inference.Config{
		Logger: logger, StatePath: filepath.Join(dir, "inference-budget.json"),
		Roles: inferencefake.Roles{
			Provider: "scenario", Model: "scenario", Driver: driver, MaxCallsPerSite: sc.Judgments.MaxCallsPerSite,
		},
		Sites: sites, Advisory: advisoryStore, Now: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return nil, fmt.Errorf("compose scenario judgments: %w", err)
	}
	return client, nil
}
