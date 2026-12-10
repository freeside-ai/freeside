package daemoncompose

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type Scenario struct {
	Name                      string
	Description               string
	Task                      string
	BaseFiles                 map[string]string
	Specification             specify.Specification
	Delivery                  map[string]string
	QuotaRefusal              *ScenarioQuotaRefusal
	SecondSubscription        bool
	OtherProjects             []ScenarioProject
	PublicationTransitionHook engine.DurableTransitionHook
	BeforeVerificationCommand func(ctx context.Context, repository string) error
	Outbound                  *ScenarioOutbound
	Judgments                 *ScenarioJudgments
	LiveWriter                bool
}

type ScenarioOutbound struct {
	Before     func(project domain.ProjectID, transport, call string)
	Research   http.RoundTripper
	Delivering func(project domain.ProjectID)
}

const (
	OutboundGitHub   = "github"
	OutboundGit      = "git"
	OutboundResearch = "research"
	OutboundProvider = "provider"
)

func (o *ScenarioOutbound) before(project domain.ProjectID, transport string) func(call string) {
	if o == nil {
		return nil
	}
	return func(call string) { o.Before(project, transport, call) }
}

type ScenarioProject struct {
	ID            domain.ProjectID
	Repo          string
	RepositoryID  int64
	Recipe        []byte
	Task          string
	BaseFiles     map[string]string
	Specification specify.Specification
	Delivery      map[string]string
}

func (s Scenario) Projects() []ScenarioProject {
	return append([]ScenarioProject{{
		ID: ScenarioProjectID, Repo: scenarioRepo, RepositoryID: scenarioRepositoryID, Recipe: ScenarioRecipe,
		Task: s.Task, BaseFiles: s.BaseFiles, Specification: s.Specification, Delivery: s.Delivery,
	}}, s.OtherProjects...)
}

func (s Scenario) ApprovedRecipes() map[domain.Digest]bool {
	approved := map[domain.Digest]bool{}
	for _, project := range s.Projects() {
		approved[verify.RecipeDigest(project.Recipe)] = true
	}
	return approved
}

func (p ScenarioProject) Dir(scenarioDir string) string {
	if p.ID == ScenarioProjectID {
		return scenarioDir
	}
	return filepath.Join(scenarioDir, "projects", string(p.ID))
}

const scenarioResearchOrigin = "https://example.com"

func (p ScenarioProject) ResearchURL() string {
	return scenarioResearchOrigin + "/research/" + string(p.ID)
}

func (p ScenarioProject) allowedPaths() []string {
	return slices.Sorted(maps.Keys(p.Delivery))
}

func (p ScenarioProject) workspace() map[string]string {
	tree := maps.Clone(p.BaseFiles)
	maps.Copy(tree, p.Delivery)
	return tree
}

type ScenarioQuotaRefusal struct {
	Window     string
	ResetAfter time.Duration
}

var scenarios = []Scenario{
	CleanScenario(), QuotaParkScenario(), QuotaMoveScenario(), QuotaNoResetScenario(), TwoProjectsScenario(),
	LiveWriterScenario(),
}

func CleanScenario() Scenario {
	title := "Describe the scenario repository"
	return Scenario{
		Name:        "clean",
		Description: "one task runs specification through publication with no findings",
		Task:        "Describe what the scenario repository is for in its README.\n",
		BaseFiles:   map[string]string{"README.md": "# Scenario repository\n"},
		Specification: specify.Specification{
			Title:   &title,
			Summary: "Say in the README what the scenario repository is for.",
			Body: "## Change\n\n" +
				"Add a paragraph to README.md saying the repository exists for scripted " +
				"Freeside runs and holds nothing else.\n\n" +
				"## Acceptance\n\n- README.md states the repository's purpose.",
			Addressals: []specify.Addressal{},
		},
		Delivery: map[string]string{
			"README.md": "# Scenario repository\n\n" +
				"This repository exists for scripted Freeside runs and holds nothing else.\n",
		},
	}
}

func QuotaParkScenario() Scenario {
	s := CleanScenario()
	s.Name = "quota-park"
	s.Description = "the provider refuses the first implementation on a quota window; " +
		"the task parks until the reset, then publishes"
	s.QuotaRefusal = &ScenarioQuotaRefusal{Window: "five_hour", ResetAfter: 2 * time.Minute}
	return s
}

func QuotaMoveScenario() Scenario {
	s := QuotaParkScenario()
	s.Name = "quota-move"
	s.Description = "the provider refuses the first implementation on a quota window; " +
		"the operator moves the parked task to the second subscription, which publishes"
	s.QuotaRefusal.ResetAfter = 30 * time.Minute
	s.SecondSubscription = true
	return s
}

func QuotaNoResetScenario() Scenario {
	s := CleanScenario()
	s.Name = "quota-no-reset"
	s.Description = "the provider refuses the first implementation on a quota window with no known reset; " +
		"the operator retries on the second subscription from the failure card, which publishes"
	s.QuotaRefusal = &ScenarioQuotaRefusal{Window: "five_hour"}
	s.SecondSubscription = true
	return s
}

const ScenarioGadgetsProjectID = domain.ProjectID("project-scenario-gadgets")

func TwoProjectsScenario() Scenario {
	s := CleanScenario()
	s.Name = "two-projects"
	s.Description = "two projects on two repositories each run one task, specification through publication"
	title := "List the gadgets the repository holds"
	s.OtherProjects = []ScenarioProject{{
		ID: ScenarioGadgetsProjectID, Repo: "freeside-scenario/gadgets", RepositoryID: 2,
		Recipe:    []byte(`{"commands":[["/bin/test","-f","gadgets.txt"]],"capture":"none"}`),
		Task:      "List the gadgets in gadgets.txt.\n",
		BaseFiles: map[string]string{"README.md": "# Gadgets repository\n"},
		Specification: specify.Specification{
			Title:   &title,
			Summary: "Add gadgets.txt with the repository's gadgets.",
			Body: "## Change\n\n" +
				"Add gadgets.txt, one gadget per line.\n\n" +
				"## Acceptance\n\n- gadgets.txt lists the gadgets.",
			Addressals: []specify.Addressal{},
		},
		Delivery: map[string]string{"gadgets.txt": "sprocket\nwidget\n"},
	}}
	return s
}

func LiveWriterScenario() Scenario {
	s := CleanScenario()
	s.Name = "live-writer"
	s.Description = "the implementer runs as a cordoned writer that streams a live transcript and waits for " +
		"one operator message, then publishes as clean does"
	s.LiveWriter = true
	return s
}

func LookupScenario(name string) (Scenario, error) {
	for _, s := range scenarios {
		if s.Name == name {
			return s, nil
		}
	}
	names := make([]string, len(scenarios))
	for i, s := range scenarios {
		names[i] = s.Name
	}
	return Scenario{}, fmt.Errorf("-scenario %q is not one of: %s", name, strings.Join(names, ", "))
}

func ListScenarios(w io.Writer) error {
	for _, s := range scenarios {
		if _, err := fmt.Fprintf(w, "%s\t%s\n", s.Name, s.Description); err != nil {
			return err
		}
	}
	return nil
}
