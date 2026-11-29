package daemoncompose

import (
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

// Scenario is one scripted run the ephemeral Scenario daemon (-driver
// Scenario) plays on the production engine composition: the task it submits,
// the repository the task runs against, and what each stage returns. Every
// stage is answered by a fake, so a run costs nothing and gives the same
// sequence of states every time. The format is private to the ephemeral tier.
type Scenario struct {
	Name        string
	Description string
	// Task is the task source `freesided submit` registers.
	Task string
	// BaseFiles is the scenario repository's one commit on main.
	BaseFiles map[string]string
	// Specification is what the specifier returns for the task.
	Specification specify.Specification
	// Delivery is the files the implementer writes over BaseFiles. Their
	// paths are the run's path allowlist.
	Delivery map[string]string
	// QuotaRefusal, when set, makes the provider refuse the first
	// implementation attempt on a quota window. With a reset the task parks
	// until the window resets; without one it raises the failure card. Either
	// way the next attempt delivers.
	QuotaRefusal *ScenarioQuotaRefusal
	// SecondSubscription seeds a second Claude subscription on its own pool
	// and a routing policy that orders both for the implementer, so a park
	// or a failure card has another agent to offer.
	SecondSubscription bool
	// OtherProjects are served beside the scenario's own project, each with
	// its own task on its own repository.
	OtherProjects []ScenarioProject
	// PublicationTransitionHook, when set, is the publication lane's
	// TransitionHook (engine.ProductionPublicationConfig). No named scenario
	// sets it: a test sets it to stop a run at a durable boundary, such as
	// before the publication effect, so the stored state it captures holds a
	// publication task with no forge effect.
	PublicationTransitionHook engine.DurableTransitionHook
	// Outbound, when set, adds outbound calls to the run and lets a test stall
	// them. No named scenario sets it.
	Outbound *ScenarioOutbound
}

// ScenarioOutbound sends a scenario through three production paths it
// otherwise skips, the base fetch, the start-authority check, and the
// research fetch, and shows a test every outbound call the composition makes
// for a project. A test sets every field.
type ScenarioOutbound struct {
	// Before is called ahead of each outbound call, with its project, one of
	// the Outbound transports, and the call's name. It takes no context, so a
	// call it blocks doesn't end at its caller's deadline. A caller that stops
	// waiting for a call still running can go on.
	Before func(project domain.ProjectID, transport, call string)
	// Research is the transport research fetches use, once Before returns.
	Research http.RoundTripper
	// Delivering is called as a project's implementer delivers, before the
	// publication lane can take the run.
	Delivering func(project domain.ProjectID)
}

// The transports ScenarioOutbound.Before names.
const (
	OutboundGitHub   = "github"
	OutboundGit      = "git"
	OutboundResearch = "research"
)

// before is Before for one project's calls on one transport, or nil with no
// Outbound.
func (o *ScenarioOutbound) before(project domain.ProjectID, transport string) func(call string) {
	if o == nil {
		return nil
	}
	return func(call string) { o.Before(project, transport, call) }
}

// ScenarioProject is one project a scenario serves: its repository, the
// recipe its image bakes, and its one task. Task through Delivery are what
// Scenario documents them as.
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

// Projects are the projects the scenario serves, its own first.
func (s Scenario) Projects() []ScenarioProject {
	return append([]ScenarioProject{{
		ID: ScenarioProjectID, Repo: scenarioRepo, RepositoryID: scenarioRepositoryID, Recipe: ScenarioRecipe,
		Task: s.Task, BaseFiles: s.BaseFiles, Specification: s.Specification, Delivery: s.Delivery,
	}}, s.OtherProjects...)
}

// ApprovedRecipes is the recipe of every project the scenario serves.
func (s Scenario) ApprovedRecipes() map[domain.Digest]bool {
	approved := map[domain.Digest]bool{}
	for _, project := range s.Projects() {
		approved[verify.RecipeDigest(project.Recipe)] = true
	}
	return approved
}

// Dir is the project's directory under the scenario's: the scenario
// directory itself for the scenario's own project, projects/<id> for any
// other.
func (p ScenarioProject) Dir(scenarioDir string) string {
	if p.ID == ScenarioProjectID {
		return scenarioDir
	}
	return filepath.Join(scenarioDir, "projects", string(p.ID))
}

// scenarioResearchOrigin is the research allowlist the seeded policy carries
// under Scenario.Outbound.
const scenarioResearchOrigin = "https://example.com"

// ResearchURL is what the project's specifier asks for under
// Scenario.Outbound.
func (p ScenarioProject) ResearchURL() string {
	return scenarioResearchOrigin + "/research/" + string(p.ID)
}

// allowedPaths is the run's path policy: exactly the files the implementer
// delivers, in sorted order.
func (p ScenarioProject) allowedPaths() []string {
	return slices.Sorted(maps.Keys(p.Delivery))
}

// workspace is the candidate's whole tree: the base with the delivery
// written over it.
func (p ScenarioProject) workspace() map[string]string {
	tree := maps.Clone(p.BaseFiles)
	maps.Copy(tree, p.Delivery)
	return tree
}

// ScenarioQuotaRefusal is the refusal a quota scenario's first
// implementation attempt fails with.
type ScenarioQuotaRefusal struct {
	Window string
	// ResetAfter is how long after the refusal the window resets: long
	// enough to watch the park, short enough to wait out the resume. Zero
	// means the refusal names no reset.
	ResetAfter time.Duration
}

var scenarios = []Scenario{CleanScenario(), QuotaParkScenario(), QuotaMoveScenario(), QuotaNoResetScenario(), TwoProjectsScenario()}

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

// QuotaParkScenario is clean with a provider quota refusal on the first
// implementation attempt (#2421).
func QuotaParkScenario() Scenario {
	s := CleanScenario()
	s.Name = "quota-park"
	s.Description = "the provider refuses the first implementation on a quota window; " +
		"the task parks until the reset, then publishes"
	s.QuotaRefusal = &ScenarioQuotaRefusal{Window: "five_hour", ResetAfter: 2 * time.Minute}
	return s
}

// QuotaMoveScenario is quota-park with a second subscription and a reset far
// enough out that the operator moves the parked task to the second agent
// before it (#2951).
func QuotaMoveScenario() Scenario {
	s := QuotaParkScenario()
	s.Name = "quota-move"
	s.Description = "the provider refuses the first implementation on a quota window; " +
		"the operator moves the parked task to the second subscription, which publishes"
	s.QuotaRefusal.ResetAfter = 30 * time.Minute
	s.SecondSubscription = true
	return s
}

// QuotaNoResetScenario is clean with a second subscription and a quota
// refusal that names no reset, so the task raises the failure card with the
// alternate-agent retry (#2951). The seed gives each pool an allowed reading
// with no reset, which the client shows beside the card's offers.
func QuotaNoResetScenario() Scenario {
	s := CleanScenario()
	s.Name = "quota-no-reset"
	s.Description = "the provider refuses the first implementation on a quota window with no known reset; " +
		"the operator retries on the second subscription from the failure card, which publishes"
	s.QuotaRefusal = &ScenarioQuotaRefusal{Window: "five_hour"}
	s.SecondSubscription = true
	return s
}

// ScenarioGadgetsProjectID is the second project the two-projects scenario
// serves.
const ScenarioGadgetsProjectID = domain.ProjectID("project-scenario-gadgets")

// TwoProjectsScenario is clean with a second project on its own repository,
// image, path allowlist, and recipe. The second recipe passes only on the
// second repository's tree.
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

// ListScenarios prints each scenario's name and description, one per line,
// for -list-scenarios.
func ListScenarios(w io.Writer) error {
	for _, s := range scenarios {
		if _, err := fmt.Fprintf(w, "%s\t%s\n", s.Name, s.Description); err != nil {
			return err
		}
	}
	return nil
}
