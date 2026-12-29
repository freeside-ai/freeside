package agentbaseline

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Prompt struct {
	Name   string
	Digest domain.Digest
}

type Selection struct {
	Model  string
	Effort domain.EffortLevel
}

type TreeInput struct {
	ClaudeEnrollment       domain.ClientEnrollment
	CodexEnrollment        *domain.ClientEnrollment
	CodexImplementer       *domain.ClientEnrollment
	ClaudeReviewEnrollment *domain.ClientEnrollment
	Writers                map[domain.RoleName]Selection
	SpecifierEscalated     *Selection
	SecondClaudeEnrollment *domain.ClientEnrollment
	ReviewModel            string
	ReviewEffort           domain.EffortLevel
	ShadowReviewModel      string
	ShadowReviewEffort     domain.EffortLevel
	JudgmentModel          string
	JudgmentEffort         domain.EffortLevel
	TermsBasisDate         string
	Prompts                map[domain.RoleName]Prompt
}

var WriterRoles = []domain.RoleName{domain.RoleSpecifier, domain.RoleImplementer, domain.RoleRemediator}

func JudgmentRoles() []domain.RoleName {
	var roles []domain.RoleName
	for _, role := range domain.AllAgentRoles {
		if len(role.Sites()) > 0 {
			roles = append(roles, role)
		}
	}
	return roles
}

func Tree(in TreeInput) (agenttree.Tree, error) {
	if in.ClaudeEnrollment.HarnessClient != domain.HarnessClientClaudeCode {
		return agenttree.Tree{}, errors.New("baseline tree: the Claude enrollment is not a claude_code enrollment")
	}
	if err := checkSecondClaudeEnrollment(in); err != nil {
		return agenttree.Tree{}, err
	}
	claudeAdapter, err := ClaudeWardAdapter()
	if err != nil {
		return agenttree.Tree{}, err
	}
	claudeRoute, err := sealRoute(domain.RouteFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		ServiceOperator: "anthropic", Protocol: "anthropic_messages",
		InferenceAuthorities: []string{"api.anthropic.com:443"},
		BillingMode:          "subscription", FallbackPolicy: "fail_closed",
		TermsBasisDate: in.TermsBasisDate,
	})
	if err != nil {
		return agenttree.Tree{}, err
	}
	tree := agenttree.Tree{
		Routes:   []agenttree.Route{{Name: in.ClaudeEnrollment.Route, Fragment: claudeRoute}},
		Adapters: []agenttree.Adapter{{Name: ClaudeAdapterName, Fragment: claudeAdapter}},
	}
	roles := map[domain.RoleName]domain.AgentSelectionNames{}
	if err := writerSelections(roles, in, in.ClaudeEnrollment); err != nil {
		return agenttree.Tree{}, err
	}
	if in.CodexImplementer != nil {
		if err := addCodexImplementer(&tree, roles, in); err != nil {
			return agenttree.Tree{}, err
		}
	}
	if in.SecondClaudeEnrollment != nil {
		if err := writerSelections(map[domain.RoleName]domain.AgentSelectionNames{}, in, *in.SecondClaudeEnrollment); err != nil {
			return agenttree.Tree{}, err
		}
	}
	var escalated []domain.AgentSelectionNames
	if in.SpecifierEscalated != nil {
		if _, ok := in.Prompts[domain.RoleSpecifier]; !ok {
			return agenttree.Tree{}, errors.New("baseline tree: an escalated specifier needs the specifier's prompt")
		}
		for _, enrollment := range []*domain.ClientEnrollment{&in.ClaudeEnrollment, in.SecondClaudeEnrollment} {
			if enrollment == nil {
				continue
			}
			names, err := escalatedSelection(in, *enrollment)
			if err != nil {
				return agenttree.Tree{}, err
			}
			escalated = append(escalated, names)
		}
	}
	switch {
	case in.CodexEnrollment != nil && in.ClaudeReviewEnrollment != nil:
		return agenttree.Tree{}, errors.New("baseline tree: the review identity has both a Codex and a Claude enrollment")
	case in.CodexEnrollment != nil:
		if err := addCodexReview(&tree, roles, in); err != nil {
			return agenttree.Tree{}, err
		}
	case in.ClaudeReviewEnrollment != nil:
		if err := addClaudeReview(&tree, roles, in, claudeRoute); err != nil {
			return agenttree.Tree{}, err
		}
	}
	if _, ok := in.Prompts[domain.RoleShadowReviewer]; ok {
		names, err := claudeSelection("shadow review", in.ClaudeEnrollment, in.ShadowReviewModel, in.ShadowReviewEffort)
		if err != nil {
			return agenttree.Tree{}, err
		}
		roles[domain.RoleShadowReviewer] = names
	}
	var judgment *domain.AgentSelectionNames
	if in.JudgmentModel != "" {
		names, err := addClaudeCall(&tree, in)
		if err != nil {
			return agenttree.Tree{}, err
		}
		judgment = &names
	}
	wardRoles := append(slices.Clone(WriterRoles), domain.RoleReviewer, domain.RoleShadowReviewer)
	for _, role := range wardRoles {
		prompt, ok := in.Prompts[role]
		if !ok {
			continue
		}
		names, ok := roles[role]
		if !ok {
			return agenttree.Tree{}, fmt.Errorf("baseline tree: role %s has a prompt but no review enrollment was adopted",
				role)
		}
		tree.Lineup = append(tree.Lineup, lineupLine(string(role), names, prompt))
		if role != domain.RoleSpecifier {
			continue
		}
		for _, names := range escalated {
			key, err := domain.LineupEscalatedKey(domain.RoleSpecifier, names.Enrollment)
			if err != nil {
				return agenttree.Tree{}, err
			}
			tree.Lineup = append(tree.Lineup, lineupLine(strings.TrimPrefix(key, domain.LineupRoleKeyPrefix), names, prompt))
		}
	}
	for _, role := range JudgmentRoles() {
		prompt, ok := in.Prompts[role]
		if !ok {
			continue
		}
		if judgment == nil {
			return agenttree.Tree{}, fmt.Errorf("baseline tree: role %s has a prompt but no judgment model was given", role)
		}
		tree.Lineup = append(tree.Lineup, lineupLine(string(role), *judgment, prompt))
	}
	tree.Sort()
	if _, err := agenttree.Render(tree); err != nil {
		return agenttree.Tree{}, fmt.Errorf("baseline tree: %w", err)
	}
	return tree, nil
}

func lineupLine(key string, names domain.AgentSelectionNames, prompt Prompt) agenttree.LineupLine {
	return agenttree.LineupLine{
		Key:       key,
		Selection: domain.LineupSelection{Names: names, PromptName: prompt.Name, PromptDigest: prompt.Digest},
	}
}

func checkSecondClaudeEnrollment(in TreeInput) error {
	second := in.SecondClaudeEnrollment
	switch {
	case second == nil:
		return nil
	case second.HarnessClient != domain.HarnessClientClaudeCode:
		return errors.New("baseline tree: the second Claude enrollment is not a claude_code enrollment")
	case second.ID == in.ClaudeEnrollment.ID || second.AuthIdentityID == in.ClaudeEnrollment.AuthIdentityID:
		return fmt.Errorf("baseline tree: the second Claude enrollment %s is the first writer's identity", second.ID)
	case second.Route != in.ClaudeEnrollment.Route:
		return fmt.Errorf("baseline tree: the second Claude enrollment names route %q, not the writer's %q",
			second.Route, in.ClaudeEnrollment.Route)
	}
	return nil
}

func writerSelections(
	roles map[domain.RoleName]domain.AgentSelectionNames, in TreeInput, enrollment domain.ClientEnrollment,
) error {
	for _, role := range WriterRoles {
		if role == domain.RoleImplementer && in.CodexImplementer != nil {
			continue
		}
		selection := in.Writers[role]
		names, err := claudeSelection("writer role "+string(role), enrollment, selection.Model, selection.Effort)
		if err != nil {
			return err
		}
		roles[role] = names
	}
	return nil
}

func escalatedSelection(in TreeInput, enrollment domain.ClientEnrollment) (domain.AgentSelectionNames, error) {
	selection := *in.SpecifierEscalated
	if selection == in.Writers[domain.RoleSpecifier] {
		return domain.AgentSelectionNames{}, fmt.Errorf(
			"baseline tree: escalated specifier %s at %s is the specifier's own selection",
			selection.Model, selection.Effort)
	}
	return claudeSelection("escalated specifier", enrollment, selection.Model, selection.Effort)
}

func claudeSelection(
	role string, enrollment domain.ClientEnrollment, model string, effort domain.EffortLevel,
) (domain.AgentSelectionNames, error) {
	return selectionNames(role, enrollment, domain.HarnessClientClaudeCode, model, effort)
}

func selectionNames(
	role string, enrollment domain.ClientEnrollment, client domain.HarnessClientKind,
	model string, effort domain.EffortLevel,
) (domain.AgentSelectionNames, error) {
	if model == "" || model == domain.ClaudeCodeNativeDefaultRouteModelID {
		return domain.AgentSelectionNames{}, fmt.Errorf("baseline tree: %s model %q names no model", role, model)
	}
	if err := explicitEffort(role, effort); err != nil {
		return domain.AgentSelectionNames{}, err
	}
	translated, err := domain.TranslateEffort(client, effort)
	if err != nil {
		return domain.AgentSelectionNames{}, fmt.Errorf("baseline tree: %s: %w", role, err)
	}
	return domain.AgentSelectionNames{
		Enrollment: string(enrollment.ID), Model: model, Effort: translated.Effective(),
	}, nil
}

func addClaudeCall(tree *agenttree.Tree, in TreeInput) (domain.AgentSelectionNames, error) {
	names, err := claudeSelection("judgment", in.ClaudeEnrollment, in.JudgmentModel, in.JudgmentEffort)
	if err != nil {
		return domain.AgentSelectionNames{}, err
	}
	adapter, err := ClaudeCallAdapter()
	if err != nil {
		return domain.AgentSelectionNames{}, err
	}
	tree.Adapters = append(tree.Adapters, agenttree.Adapter{Name: ClaudeCallAdapterName, Fragment: adapter})
	return names, nil
}

func addClaudeReview(
	tree *agenttree.Tree, roles map[domain.RoleName]domain.AgentSelectionNames, in TreeInput,
	route domain.RouteFragment,
) error {
	enrollment := *in.ClaudeReviewEnrollment
	if enrollment.HarnessClient != domain.HarnessClientClaudeCode {
		return errors.New("baseline tree: the Claude review enrollment is not a claude_code enrollment")
	}
	names, err := claudeSelection("review", enrollment, in.ReviewModel, in.ReviewEffort)
	if err != nil {
		return err
	}
	if enrollment.Route != in.ClaudeEnrollment.Route {
		tree.Routes = append(tree.Routes, agenttree.Route{Name: enrollment.Route, Fragment: route})
	}
	roles[domain.RoleReviewer] = names
	return nil
}

func addCodexReview(tree *agenttree.Tree, roles map[domain.RoleName]domain.AgentSelectionNames, in TreeInput) error {
	enrollment := *in.CodexEnrollment
	if enrollment.HarnessClient != domain.HarnessClientCodexCLI {
		return errors.New("baseline tree: the Codex enrollment is not a codex_cli enrollment")
	}
	if enrollment.Route == in.ClaudeEnrollment.Route {
		return fmt.Errorf("baseline tree: both enrollments name route %q", enrollment.Route)
	}
	names, err := selectionNames("review", enrollment, domain.HarnessClientCodexCLI, in.ReviewModel, in.ReviewEffort)
	if err != nil {
		return err
	}
	adapter, err := CodexReviewAdapter()
	if err != nil {
		return err
	}
	if err := addCodexRoute(tree, enrollment.Route, in.TermsBasisDate); err != nil {
		return err
	}
	tree.Adapters = append(tree.Adapters, agenttree.Adapter{Name: CodexAdapterName, Fragment: adapter})
	roles[domain.RoleReviewer] = names
	return nil
}

func addCodexImplementer(
	tree *agenttree.Tree, roles map[domain.RoleName]domain.AgentSelectionNames, in TreeInput,
) error {
	enrollment := *in.CodexImplementer
	if enrollment.HarnessClient != domain.HarnessClientCodexCLI {
		return errors.New("baseline tree: the Codex implementer enrollment is not a codex_cli enrollment")
	}
	selection := in.Writers[domain.RoleImplementer]
	names, err := selectionNames("Codex implementer", enrollment, domain.HarnessClientCodexCLI,
		selection.Model, selection.Effort)
	if err != nil {
		return err
	}
	adapter, err := CodexImplementationAdapter()
	if err != nil {
		return err
	}
	if err := addCodexRoute(tree, enrollment.Route, in.TermsBasisDate); err != nil {
		return err
	}
	tree.Adapters = append(tree.Adapters, agenttree.Adapter{Name: CodexImplementationAdapterName, Fragment: adapter})
	roles[domain.RoleImplementer] = names
	return nil
}

func addCodexRoute(tree *agenttree.Tree, name, termsBasisDate string) error {
	route, err := CodexSubscriptionRoute(termsBasisDate)
	if err != nil {
		return err
	}
	for _, existing := range tree.Routes {
		switch {
		case existing.Name != name:
		case existing.Fragment.Digest == route.Digest:
			return nil
		default:
			return fmt.Errorf("baseline tree: route %q is both the ChatGPT subscription route and another route", name)
		}
	}
	tree.Routes = append(tree.Routes, agenttree.Route{Name: name, Fragment: route})
	return nil
}

func explicitEffort(role string, effort domain.EffortLevel) error {
	if effort == "" || effort == domain.EffortHarnessDefault || !slices.Contains(domain.AllEffortLevels, effort) {
		return fmt.Errorf("baseline tree: %s effort %q names no effort for the launch to pass", role, effort)
	}
	return nil
}

func sealRoute(route domain.RouteFragment) (domain.RouteFragment, error) {
	digest, err := route.ComputeDigest()
	if err != nil {
		return domain.RouteFragment{}, err
	}
	route.Digest = digest
	return route, route.Validate()
}
