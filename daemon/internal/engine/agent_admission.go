package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrAgentNotAdmissible = errors.New("the role's agent does not pass admission")

type AgentAdmissionRefusal struct {
	Refusal domain.AdmissionRefusal
	err     error
}

func (e *AgentAdmissionRefusal) Error() string { return e.err.Error() }

func (e *AgentAdmissionRefusal) Unwrap() error { return e.err }

const cliSubmissionIdentityPrefix = "cli:"

type AgentSelection struct {
	Tree                  agenttree.Tree
	LineupRevision        domain.Digest
	Launch                func(domain.RoleName) (domain.LaunchSpec, error)
	EffectiveEgress       []string
	VendorEffectiveEgress map[domain.AgentVendor][]string
	AttemptBudget         time.Duration
	ExpiryMargin          time.Duration
	Gate                  func(context.Context) error
}

func (s AgentSelection) egressFor(vendor domain.AgentVendor) []string {
	if len(s.VendorEffectiveEgress) > 0 {
		return s.VendorEffectiveEgress[vendor]
	}
	return s.EffectiveEgress
}

func harnessVendor(client domain.HarnessClientKind) domain.AgentVendor {
	switch client {
	case domain.HarnessClientClaudeCode:
		return domain.AgentVendorClaude
	case domain.HarnessClientCodexCLI:
		return domain.AgentVendorCodex
	case domain.HarnessClientAntigravityCLI:
		return domain.AgentVendorAntigravity
	}
	return ""
}

type RoleAgent struct {
	Line       domain.LineupSelection
	TaskLine   *domain.TaskLine
	Card       *domain.AlternateAgentRetry
	Route      domain.RouteFragment
	Models     *domain.RouteModelList
	Identity   domain.AuthIdentity
	Enrollment domain.ClientEnrollment
	Generation domain.EnrollmentGeneration
	Catalog    *domain.DiscoveredModelCatalog
	Selection  domain.AgentSelection
	Adapter    domain.AdapterFragment

	label *string
}

func (a RoleAgent) Select(adapter domain.AdapterFragment) (RoleAgent, error) {
	selection, err := domain.ResolveAgentSelection(domain.AgentSelectionInput{
		Names: a.Line.Names, Identity: a.Identity, Enrollment: a.Enrollment, Adapter: adapter, Catalog: a.Catalog,
		Models: a.Models,
	})
	if err != nil {
		return RoleAgent{}, hideCause(a.label, "its selection does not resolve against its enrollment", err)
	}
	a.Selection, a.Adapter = selection, adapter
	if a.label == nil && a.Catalog != nil {
		text := a.Line.TaskLineSelection().Text()
		a.label = &text
	}
	return a, nil
}

func (a RoleAgent) describe() string {
	if a.label != nil {
		return *a.label
	}
	return "the line's selection"
}

func (a RoleAgent) Describe() string {
	return a.describe()
}

func (a RoleAgent) refusalAgent() *string {
	if a.label == nil {
		return nil
	}
	text := *a.label
	return &text
}

type hiddenCause struct {
	msg string
	err error
}

func (e hiddenCause) Error() string { return e.msg }

func (e hiddenCause) Unwrap() error { return e.err }

func hideCause(label *string, msg string, err error) error {
	if label != nil {
		return fmt.Errorf("%s: %s: %w", *label, msg, err)
	}
	return hiddenCause{msg: msg, err: err}
}

type enrollmentNotHeld struct {
	err error
}

func (e enrollmentNotHeld) Error() string { return e.err.Error() }

func (e enrollmentNotHeld) Unwrap() error { return e.err }

type cardRefusal struct {
	err error
}

func (e cardRefusal) Error() string { return e.err.Error() }

func (e cardRefusal) Unwrap() error { return e.err }

func unservedPart(err error, agent RoleAgent) *domain.AdmissionUnserved {
	if agent.Card != nil || errors.As(err, new(cardRefusal)) {
		return nil
	}
	if errors.As(err, new(enrollmentNotHeld)) {
		return &domain.AdmissionUnserved{Part: domain.AgentSelectionPartEnrollment}
	}
	var part domain.AgentSelectionPart
	switch {
	case agent.Enrollment.ID == "":
		return nil
	case errors.Is(err, domain.ErrDiscoveredModelUnserved):
		part = domain.AgentSelectionPartModel
	case errors.Is(err, domain.ErrDiscoveredEffortUnserved):
		part = domain.AgentSelectionPartEffort
	default:
		return nil
	}
	id := agent.Enrollment.ID
	return &domain.AdmissionUnserved{Part: part, EnrollmentID: &id}
}

func CheckTaskLineSelection(
	ctx context.Context, st *store.Store, tree agenttree.Tree,
	launch func(domain.RoleName) (domain.LaunchSpec, error), role domain.RoleName,
	selection domain.TaskLineSelection,
) error {
	spec, err := launch(role)
	if err != nil {
		return fmt.Errorf("role %s launch: %w", role, err)
	}
	var waived []domain.LaunchCapability
	if role == domain.RoleReviewer || role == domain.RoleShadowReviewer {
		waived = append(waived, domain.LaunchCapAuxiliaryInferenceControl)
	}
	return st.Read(ctx, func(tx *store.ReadTx) error {
		agent, err := resolveNames(ctx, tx, tree, selection.Names(), nil)
		if err != nil {
			return err
		}
		agent.Line.Names = selection.Names()
		adapter, err := tree.AdapterForLaunch(agent.Enrollment.HarnessClient, spec, selection.Effort, waived...)
		if err != nil {
			return hideCause(nil, "no one adapter launches its selection", err)
		}
		if _, err := checkCodexWriterJoin(role, agent, adapter, spec); err != nil {
			return err
		}
		_, err = agent.Select(adapter)
		return err
	})
}

func ResolveRole(
	ctx context.Context, st *store.Store, tree agenttree.Tree, role domain.RoleName,
) (RoleAgent, error) {
	var agent RoleAgent
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		agent, err = resolveRole(ctx, tx, tree, role, domain.DaemonHostID)
		return err
	})
	if err != nil {
		return RoleAgent{}, fmt.Errorf("role %s: %w", role, errors.Join(ErrAgentNotAdmissible, err))
	}
	return agent, nil
}

func RoleHarnessClient(
	ctx context.Context, st *store.Store, tree agenttree.Tree, role domain.RoleName,
) (domain.HarnessClientKind, error) {
	var agent RoleAgent
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		agent, err = resolveRoleLine(ctx, tx, tree, role, domain.DaemonHostID)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("role %s: %w", role, errors.Join(ErrAgentNotAdmissible, err))
	}
	return agent.Enrollment.HarnessClient, nil
}

func (s AgentSelection) AdapterProofSubstitutes(
	ctx context.Context, st *store.Store, role domain.RoleName,
) ([]RoleAgent, error) {
	line, err := lineupLine(s.Tree, role)
	if err != nil {
		return nil, fmt.Errorf("role %s: %w", role, err)
	}
	var substitutes []RoleAgent
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		client, err := lineupClient(ctx, tx, line)
		if err != nil {
			return err
		}
		identities, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, identity := range identities {
			if !identity.Enabled {
				continue
			}
			enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
			if err != nil {
				return err
			}
			for _, enrollment := range enrollments {
				agent, ok, err := s.adapterProofSubstitute(ctx, tx, line, client, identity, enrollment)
				if err != nil {
					return err
				}
				if ok {
					substitutes = append(substitutes, agent)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(substitutes, func(a, b RoleAgent) int { return cmp.Compare(a.Enrollment.ID, b.Enrollment.ID) })
	return substitutes, nil
}

func (s AgentSelection) adapterProofSubstitute(
	ctx context.Context, tx *store.ReadTx, line domain.LineupSelection, client domain.HarnessClientKind,
	identity domain.AuthIdentity, enrollment domain.ClientEnrollment,
) (RoleAgent, bool, error) {
	if enrollment.ID == domain.ClientEnrollmentID(line.Names.Enrollment) ||
		domain.ValidateEnrollmentIdentityBinding(identity, enrollment) != nil {
		return RoleAgent{}, false, nil
	}
	catalog, err := readCatalog(ctx, tx, enrollment.ID)
	if err != nil {
		return RoleAgent{}, false, err
	}
	if !lineupServes(enrollment, catalog, line, client) {
		return RoleAgent{}, false, nil
	}
	route, ok := s.Tree.Route(enrollment.Route)
	if !ok {
		return RoleAgent{}, false, nil
	}
	egress := s.egressFor(harnessVendor(enrollment.HarnessClient))
	if len(egress) == 0 {
		return RoleAgent{}, false, nil
	}
	for _, authority := range egress {
		if !slices.Contains(route.InferenceAuthorities, authority) {
			return RoleAgent{}, false, nil
		}
	}
	line.Names.Enrollment = string(enrollment.ID)
	agent, err := resolveNames(ctx, tx, s.Tree, line.Names, lineupText(line))
	if err != nil {
		return RoleAgent{}, false, err
	}
	agent.Line = line
	agent.Generation, err = tx.CurrentEnrollmentGenerationOn(ctx, enrollment.ID, domain.DaemonHostID)
	if errors.Is(err, store.ErrNotFound) {
		return RoleAgent{}, false, nil
	}
	if err != nil {
		return RoleAgent{}, false, err
	}
	if err := agent.requireUnmarked(ctx, tx); errors.Is(err, domain.ErrGenerationIntegrityMarked) {
		return RoleAgent{}, false, nil
	} else if err != nil {
		return RoleAgent{}, false, err
	}
	return agent, true, nil
}

func lineupLine(tree agenttree.Tree, role domain.RoleName) (domain.LineupSelection, error) {
	lineup, err := tree.ResolveLineup()
	if err != nil {
		return domain.LineupSelection{}, err
	}
	line, ok := lineup.Line(role)
	if !ok {
		return domain.LineupSelection{}, errors.New("the lineup has no line for it")
	}
	return line, nil
}

func lineupText(line domain.LineupSelection) *string {
	text := line.TaskLineSelection().Text()
	return &text
}

func resolveRole(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, role domain.RoleName, host domain.ExecutionHostID,
) (RoleAgent, error) {
	agent, err := resolveRoleLine(ctx, tx, tree, role, host)
	if err != nil {
		return RoleAgent{}, err
	}
	if err := agent.requireUnmarked(ctx, tx); err != nil {
		return RoleAgent{}, err
	}
	return agent, nil
}

func resolveRoleLine(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, role domain.RoleName, host domain.ExecutionHostID,
) (RoleAgent, error) {
	line, err := lineupLine(tree, role)
	if err != nil {
		return RoleAgent{}, err
	}
	agent, err := resolveNames(ctx, tx, tree, line.Names, lineupText(line))
	if err != nil {
		return RoleAgent{}, err
	}
	agent.Line = line
	if err := agent.readGeneration(ctx, tx, host); err != nil {
		return RoleAgent{}, err
	}
	return agent, nil
}

func resolveAttemptRole(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, runID domain.RunID, role domain.RoleName,
	host domain.ExecutionHostID,
) (RoleAgent, error) {
	card, carded, err := attemptCard(ctx, tx, runID, role)
	if err != nil {
		return RoleAgent{}, err
	}
	if carded {
		agent, err := resolveCardAgent(ctx, tx, tree, role, card, host)
		if err != nil {
			return RoleAgent{}, cardRefusal{err: err}
		}
		if err := agent.requireUnmarked(ctx, tx); err != nil {
			return RoleAgent{}, err
		}
		return agent, nil
	}
	taskLine, found, err := RunTaskLine(ctx, tx, tree, runID, role)
	if err != nil {
		return RoleAgent{}, err
	}
	if !found {
		return resolveRole(ctx, tx, tree, role, host)
	}
	agent, err := resolveLineAgent(ctx, tx, tree, role, taskLine, host)
	if err != nil {
		return RoleAgent{}, err
	}
	if err := agent.requireUnmarked(ctx, tx); err != nil {
		return RoleAgent{}, err
	}
	return agent, nil
}

func taskLineNames(line domain.TaskLine) (domain.AgentSelectionNames, error) {
	if line.Encoding == domain.TaskLineEncodingV1 {
		return domain.AgentSelectionNames{}, legacyTaskLine(line)
	}
	if line.Selection == nil {
		return domain.AgentSelectionNames{}, fmt.Errorf("task line %s selects nothing: %w",
			line.ID, domain.ErrInvalidTaskLineSelection)
	}
	return line.Selection.Names(), nil
}

func legacyTaskLine(line domain.TaskLine) error {
	return fmt.Errorf("task line %s names a tree agent; set a v2 line with `freesided task-line`", line.ID)
}

func resolveLineAgent(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, role domain.RoleName, taskLine domain.TaskLine,
	host domain.ExecutionHostID,
) (RoleAgent, error) {
	line, err := lineupLine(tree, role)
	if err != nil {
		return RoleAgent{}, err
	}
	names, err := taskLineNames(taskLine)
	if err != nil {
		return RoleAgent{}, err
	}
	var label *string
	bases, basis, err := counterpartBases(ctx, tx, tree, line, taskLine)
	if err != nil {
		return RoleAgent{}, fmt.Errorf("task line %s: %w", taskLine.ID, err)
	}
	if bases != nil {
		counterpart, err := escalatedCounterpart(tree, taskLine.Role, names, bases, basis)
		if err != nil {
			return RoleAgent{}, fmt.Errorf("task line %s: %w", taskLine.ID, err)
		}
		label = lineupText(counterpart)
	}
	agent, err := resolveNames(ctx, tx, tree, names, label)
	if err != nil {
		return RoleAgent{}, fmt.Errorf("task line %s: %w", taskLine.ID, err)
	}
	line.Names = names
	agent.Line, agent.TaskLine = line, &taskLine
	if err := agent.readGeneration(ctx, tx, host); err != nil {
		return RoleAgent{}, err
	}
	return agent, nil
}

func resolveCardAgent(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, role domain.RoleName, card domain.AlternateAgentRetry,
	host domain.ExecutionHostID,
) (RoleAgent, error) {
	line, err := lineupLine(tree, role)
	if err != nil {
		return RoleAgent{}, err
	}
	names, err := cardNames(card)
	if err != nil {
		return RoleAgent{}, err
	}
	agent, err := resolveNames(ctx, tx, tree, names, nil)
	if err != nil {
		return RoleAgent{}, fmt.Errorf("card record %s: %w", card.ID, err)
	}
	if err := agent.readGeneration(ctx, tx, host); err != nil {
		return RoleAgent{}, err
	}
	if err := regateCardAgent(ctx, tx, card, agent); err != nil {
		return RoleAgent{}, fmt.Errorf("card record %s: %w", card.ID, err)
	}
	line.Names = names
	agent.Line, agent.Card = line, &card
	return agent, nil
}

func cardNames(card domain.AlternateAgentRetry) (domain.AgentSelectionNames, error) {
	if card.Selection == nil {
		return domain.AgentSelectionNames{}, fmt.Errorf(
			"card record %s names a tree agent, which the tree no longer carries; choose again on the task's card",
			card.ID)
	}
	return card.Selection.Names(), nil
}

func counterpartBases(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, line domain.LineupSelection, taskLine domain.TaskLine,
) ([]string, string, error) {
	if taskLine.Source == domain.TaskLineSourceTriage {
		return []string{line.Names.Enrollment}, "lineup enrollment " + line.Names.Enrollment, nil
	}
	if taskLine.Role != domain.RoleSpecifier || !taskLine.Source.CarriesProvenance() {
		return nil, "", nil
	}
	policy, err := routingPolicyRevision(ctx, tx, taskLine.Provenance.PolicyRevision)
	if err != nil {
		return nil, "", err
	}
	if taskLine.Source == domain.TaskLineSourceAlternateAgentMove {
		record, err := tx.GetAlternateAgentRetry(ctx, domain.Digest(taskLine.SetBy))
		if err != nil {
			return nil, "", err
		}
		if record.Selection != nil {
			enrollment, err := lineEnrollment(taskLine)
			if err != nil {
				return nil, "", err
			}
			if slices.Contains(roleOrder(policy, taskLine.Role), enrollment) {
				return nil, "", nil
			}
		}
	}
	if policyOrdersLine(tree, policy, taskLine, false) {
		return nil, "", nil
	}
	enrollments := []string{}
	for _, enrollment := range roleOrder(policy, taskLine.Role) {
		enrollments = append(enrollments, string(enrollment))
	}
	return enrollments, fmt.Sprintf("an enrollment routing policy revision %d orders", policy.Revision), nil
}

func lineEnrollment(line domain.TaskLine) (domain.ClientEnrollmentID, error) {
	if line.Selection == nil {
		return "", legacyTaskLine(line)
	}
	return line.Selection.EnrollmentID, nil
}

func escalatedCounterpart(
	tree agenttree.Tree, role domain.RoleName, names domain.AgentSelectionNames, bases []string, basis string,
) (domain.LineupSelection, error) {
	lineup, err := tree.ResolveLineup()
	if err != nil {
		return domain.LineupSelection{}, err
	}
	var named []string
	for _, base := range bases {
		counterpart, ok := lineup.EscalatedCounterpart(role, base)
		if !ok {
			continue
		}
		if counterpart.Names == names {
			return counterpart, nil
		}
		named = append(named, *lineupText(counterpart))
	}
	if len(named) == 0 {
		return domain.LineupSelection{}, fmt.Errorf("the lineup names no escalated counterpart for %s's %s",
			role, basis)
	}
	return domain.LineupSelection{}, fmt.Errorf("it selects other than %s, the escalated counterpart of %s",
		strings.Join(named, " or "), basis)
}

func (a RoleAgent) SelectionSource() (domain.AgentSelectionSource, domain.Digest) {
	if a.Card != nil {
		return domain.AgentSelectionSourceCard, a.Card.ID
	}
	if a.TaskLine != nil {
		return domain.AgentSelectionSourceTaskLine, a.TaskLine.ID
	}
	return domain.AgentSelectionSourceLineup, ""
}

func resolveNames(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, names domain.AgentSelectionNames, label *string,
) (RoleAgent, error) {
	agent := RoleAgent{label: label}
	var err error
	if agent.Enrollment, err = tx.GetClientEnrollment(ctx, domain.ClientEnrollmentID(names.Enrollment)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			err = enrollmentNotHeld{err: err}
		}
		return RoleAgent{}, hideCause(label, "its enrollment cannot be read", err)
	}
	if agent.Identity, err = tx.GetAuthIdentity(ctx, agent.Enrollment.AuthIdentityID); err != nil {
		return RoleAgent{}, fmt.Errorf("auth identity %s: %w", agent.Enrollment.AuthIdentityID, err)
	}
	if err := domain.ValidateEnrollmentIdentityBinding(agent.Identity, agent.Enrollment); err != nil {
		return RoleAgent{}, fmt.Errorf("enrollment %s: %w", agent.Enrollment.ID, err)
	}
	if !agent.Identity.Enabled {
		return RoleAgent{}, fmt.Errorf("enrollment %s: identity %s is disabled: %w",
			agent.Enrollment.ID, agent.Identity.ID, domain.ErrAgentJoinInvalid)
	}
	route, ok := tree.Route(agent.Enrollment.Route)
	if !ok {
		return RoleAgent{}, fmt.Errorf("enrollment %s is enrolled through route %q, which the tree lacks: %w",
			agent.Enrollment.ID, agent.Enrollment.Route, domain.ErrAgentJoinInvalid)
	}
	agent.Route, agent.Models = route, tree.RouteModels(agent.Enrollment.Route)
	if agent.Catalog, err = readCatalog(ctx, tx, agent.Enrollment.ID); err != nil {
		return RoleAgent{}, err
	}
	return agent, nil
}

func (a *RoleAgent) readGeneration(ctx context.Context, tx *store.ReadTx, host domain.ExecutionHostID) error {
	var err error
	a.Generation, err = tx.CurrentEnrollmentGenerationOn(ctx, a.Enrollment.ID, host)
	if a.Enrollment.AuthMethod.SignsInPerHost() && errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("enrollment %s on host %s: %w: %w", a.Enrollment.ID, host, domain.ErrNoAntigravitySignIn, err)
	}
	if err != nil {
		return fmt.Errorf("enrollment %s holds no store generation: %w", a.Enrollment.ID, err)
	}
	return nil
}

func (a *RoleAgent) requireUnmarked(ctx context.Context, tx *store.ReadTx) error {
	err := tx.RequireGenerationUnmarked(ctx, a.Enrollment.ID, a.Generation.Ordinal)
	if a.Enrollment.AuthMethod.SignsInPerHost() && errors.Is(err, domain.ErrGenerationIntegrityMarked) {
		return fmt.Errorf("enrollment %s on host %s: %w: %w",
			a.Enrollment.ID, a.Generation.ExecutionHostID, domain.ErrNoAntigravitySignIn, err)
	}
	return err
}

func RunTaskLine(
	ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, runID domain.RunID, role domain.RoleName,
) (line domain.TaskLine, found bool, err error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return domain.TaskLine{}, false, err
	}
	if run.TaskID == "" {
		return domain.TaskLine{}, false, fmt.Errorf("run %s names no task, so its task lines cannot be read", runID)
	}
	heads, err := tx.TaskLineHeads(ctx, run.TaskID)
	if err != nil {
		return domain.TaskLine{}, false, err
	}
	if line, found = heads[role]; !found {
		return domain.TaskLine{}, false, nil
	}
	if err := anchorTaskLine(ctx, tx, tree, line); err != nil {
		return domain.TaskLine{}, false, fmt.Errorf("task line %s, set by %s %q: %w", line.ID, line.Source, line.SetBy, err)
	}
	if line.Cleared {
		return domain.TaskLine{}, false, nil
	}
	return line, true, nil
}

func anchorTaskLine(ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, line domain.TaskLine) error {
	task, err := tx.GetTask(ctx, line.TaskID)
	if err != nil {
		return err
	}
	switch line.Source {
	case domain.TaskLineSourceSubmitTask:
		if !line.SetAt.Equal(task.CreatedAt) {
			return fmt.Errorf("it was set at %s, its task was created at %s",
				line.SetAt.Format(time.RFC3339Nano), task.CreatedAt.Format(time.RFC3339Nano))
		}
		submission, err := tx.GetTaskSubmission(ctx, line.SetBy)
		if err != nil {
			return err
		}
		if submission.TaskID != line.TaskID {
			return fmt.Errorf("that command created task %s", submission.TaskID)
		}
		return submittedLineBacked(submission.TaskLines, line)
	case domain.TaskLineSourceCLISubmit:
		if !line.SetAt.Equal(task.CreatedAt) {
			return fmt.Errorf("it was set at %s, its task was created at %s",
				line.SetAt.Format(time.RFC3339Nano), task.CreatedAt.Format(time.RFC3339Nano))
		}
		if !strings.HasPrefix(line.SetBy, cliSubmissionIdentityPrefix) {
			return errors.New("that is not a CLI submission identity")
		}
		submission, err := tx.GetManualSubmission(ctx, line.SetBy)
		if err != nil {
			return fmt.Errorf("manual submission: %w", err)
		}
		run, err := tx.GetRun(ctx, domain.SpecificationRunIDForImplementation(submission.ImplementationRunID))
		if err != nil {
			return err
		}
		if run.TaskID != line.TaskID {
			return fmt.Errorf("that submission created task %s", run.TaskID)
		}
		return submittedLineBacked(submission.TaskLines, line)
	case domain.TaskLineSourceProposalStart:
		command, err := tx.GetCommand(ctx, line.SetBy)
		if err != nil {
			return err
		}
		if command.Action != domain.ActionStart && command.Action != domain.ActionStartWithChanges {
			return errors.New("that command is not a proposal start")
		}
		if command.DeviceID == signet.UnattendedInitiatorDeviceID {
			return errors.New("that command is an unattended start, not an operator choice")
		}
		instance, _, err := tx.ProposalForItem(ctx, command.ItemID)
		if err != nil {
			return err
		}
		decision, err := tx.ProposalDecisionForInstance(ctx, instance.ID)
		if err != nil {
			return err
		}
		if decision == nil || decision.CommandID != line.SetBy {
			return errors.New("that command is not the proposal's recorded decision")
		}
		if !decision.DecidedAt.Equal(line.SetAt) {
			return errors.New("the line was not set at the proposal's decision instant")
		}
		taskID, err := tx.ProposalTask(ctx, command.ItemID)
		if err != nil {
			return err
		}
		if taskID != line.TaskID {
			return fmt.Errorf("that proposal starts task %s", taskID)
		}
		return nil
	case domain.TaskLineSourceRouter:
		return anchorRouterLine(ctx, tx, tree, line)
	case domain.TaskLineSourceAlternateAgentMove:
		return anchorAlternateAgentMoveLine(ctx, tx, tree, line)
	case domain.TaskLineSourceTriage:
		if line.Role != domain.RoleSpecifier {
			return fmt.Errorf("a triage line sets only the specifier, not the %s", line.Role)
		}
		if line.SetBy != string(line.TaskID) {
			return errors.New("a triage line cites its own task's triage record, and this one cites another")
		}
		record, found, err := tx.GetTaskTriage(ctx, line.TaskID)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("its task has no triage record")
		}
		if !record.Escalated {
			return errors.New("its task's triage record did not escalate")
		}
		if line.Version != 1 {
			return errors.New("triage sets only the specifier's first version")
		}
		if !line.SetAt.Equal(record.RecordedAt) {
			return errors.New("the line was not set at its task's triage instant")
		}
		return nil
	case domain.TaskLineSourceCLILineChange, domain.TaskLineSourceClientLineChange:
		change, err := tx.GetTaskLineChange(ctx, domain.Digest(line.SetBy))
		if err != nil {
			return err
		}
		if !change.Backs(line) {
			return errors.New("that change names another task, role, selection, version, or instant")
		}
		return nil
	}
	return fmt.Errorf("source %q is not a task line source", line.Source)
}

func anchorRouterLine(ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, line domain.TaskLine) error {
	if line.SetBy != routerSetBy(line.TaskID) {
		return errors.New("it does not name its own task's routing")
	}
	if line.Version != 1 {
		if line.Role != domain.RoleSpecifier || line.Version != 2 || line.PredecessorID == nil {
			return errors.New("the router sets only a role's first version, or an escalated specifier's second")
		}
		predecessor, err := tx.GetTaskLine(ctx, *line.PredecessorID)
		if err != nil {
			return err
		}
		if predecessor.Source != domain.TaskLineSourceTriage {
			return errors.New("the router sets a specifier's second version only over its triage line")
		}
	}
	return anchorLinePolicy(ctx, tx, tree, line)
}

func anchorAlternateAgentMoveLine(ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, line domain.TaskLine) error {
	record, err := tx.GetAlternateAgentRetry(ctx, domain.Digest(line.SetBy))
	if err != nil {
		return err
	}
	if record.TaskID != line.TaskID || !record.ParkedMove() {
		return errors.New("its record is not a move of its own task")
	}
	receipt, _, err := tx.GetCommandReceipt(ctx, record.CommandID)
	if err != nil {
		return fmt.Errorf("its record's command: %w", err)
	}
	if move := receipt.ParkedTaskMove; move == nil || move.Retry.ID != record.ID {
		return errors.New("its record's command did not move the task")
	}
	if !line.SetAt.Equal(record.RecordedAt) || line.Provenance.Pool != record.Pool {
		return errors.New("it was not set at its record's instant on its record's pool")
	}
	if record.Selection == nil {
		if line.Role == record.Role {
			return fmt.Errorf("its record %s moved the role to a tree agent, which the tree no longer carries",
				record.ID)
		}
		return anchorLinePolicy(ctx, tx, tree, line)
	}
	if line.Selection == nil || line.Selection.EnrollmentID != record.Selection.EnrollmentID {
		return errors.New("it selects another enrollment than its record moved the task to")
	}
	if line.Role == record.Role {
		if *line.Selection != *record.Selection {
			return errors.New("its record moved the role to another selection")
		}
	} else if err := moveLineTuple(ctx, tx, tree, line); err != nil {
		return err
	}
	return anchorMovePolicy(ctx, tx, tree, line)
}

func moveLineTuple(ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, line domain.TaskLine) error {
	lineup, err := tree.ResolveLineup()
	if err != nil {
		return err
	}
	enrollment := string(line.Selection.EnrollmentID)
	runs := func(lineupLine domain.LineupSelection) bool {
		return lineupLine.Names.Model == line.Selection.ModelID && lineupLine.Names.Effort == line.Selection.Effort
	}
	if standard, ok := lineup.Line(line.Role); ok && runs(standard) {
		return nil
	}
	if counterpart, ok := lineup.EscalatedCounterpart(line.Role, enrollment); ok && runs(counterpart) {
		escalated, err := taskEscalated(ctx, tx, line.TaskID)
		if err != nil {
			return err
		}
		if escalated && line.Role == domain.RoleSpecifier {
			return nil
		}
	}
	return errors.New("it selects other than its role's lineup model and effort on its record's enrollment")
}

func anchorMovePolicy(ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, line domain.TaskLine) error {
	revision := line.Provenance.PolicyRevision
	policy, err := routingPolicyRevision(ctx, tx, revision)
	if err != nil {
		return err
	}
	if policy.SetAt.After(line.SetAt) {
		return fmt.Errorf("routing policy revision %d was set after the line", revision)
	}
	if !slices.Contains(roleOrder(policy, line.Role), line.Selection.EnrollmentID) {
		return fmt.Errorf("routing policy revision %d does not order the line's enrollment for its role", revision)
	}
	if line.Provenance.Tier != domain.TaskLineSelectionPolicyOrder {
		return fmt.Errorf("a move routes at the %s tier", domain.TaskLineSelectionPolicyOrder)
	}
	if policyOrdersPassedOver(policy, line.Provenance.PassedOver) {
		return nil
	}
	escalated, err := taskEscalated(ctx, tx, line.TaskID)
	if err != nil {
		return err
	}
	if !escalated {
		return fmt.Errorf("routing policy revision %d orders nothing the line passed over", revision)
	}
	return nil
}

func policyOrdersPassedOver(policy domain.RoutingPolicy, passedOver *domain.TaskLinePassedOverMark) bool {
	return passedOver == nil || passedOver.Enrollment != "" &&
		slices.ContainsFunc(policy.Roles, func(role domain.RoutingPolicyRole) bool {
			return slices.Contains(roleOrder(policy, role.Role), passedOver.Enrollment)
		})
}

func anchorLinePolicy(ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, line domain.TaskLine) error {
	revision := line.Provenance.PolicyRevision
	policy, err := routingPolicyRevision(ctx, tx, revision)
	if err != nil {
		return err
	}
	if policy.SetAt.After(line.SetAt) {
		return fmt.Errorf("routing policy revision %d was set after the line", revision)
	}
	ordered := policyOrdersLine(tree, policy, line, false)
	passedOverOrdered := policyOrdersPassedOver(policy, line.Provenance.PassedOver)
	escalated := false
	if !ordered || !passedOverOrdered {
		if escalated, err = taskEscalated(ctx, tx, line.TaskID); err != nil {
			return err
		}
	}
	if !ordered && line.Role == domain.RoleSpecifier && escalated {
		ordered = policyOrdersLine(tree, policy, line, true)
	}
	if !ordered {
		return fmt.Errorf("routing policy revision %d does not order the line's selection for its role", revision)
	}
	if !passedOverOrdered && !escalated {
		return fmt.Errorf("routing policy revision %d orders nothing the line passed over", revision)
	}
	if line.Provenance.Tier == domain.TaskLineSelectionDrainFirstAccount &&
		(policy.DrainFirstAccount == nil || *policy.DrainFirstAccount != line.Provenance.Pool) {
		return fmt.Errorf("routing policy revision %d drains no such account first", revision)
	}
	return nil
}

func policyOrdersLine(tree agenttree.Tree, policy domain.RoutingPolicy, line domain.TaskLine, escalated bool) bool {
	if _, ok := policyRole(policy, line.Role); !ok || line.Cleared {
		return false
	}
	selection, err := lineSelection(line)
	if err != nil || !slices.Contains(roleOrder(policy, line.Role), selection.EnrollmentID) {
		return false
	}
	lineup, err := tree.ResolveLineup()
	if err != nil {
		return false
	}
	want, bound := lineup.Line(line.Role)
	if escalated {
		want, bound = lineup.EscalatedCounterpart(line.Role, string(selection.EnrollmentID))
	}
	if !bound {
		return false
	}
	return selection.ModelID == want.Names.Model && selection.Effort == want.Names.Effort
}

func routingPolicyRevision(ctx context.Context, tx *store.ReadTx, revision int) (domain.RoutingPolicy, error) {
	policies, err := tx.RoutingPolicyRevisions(ctx)
	if err != nil {
		return domain.RoutingPolicy{}, err
	}
	i := slices.IndexFunc(policies, func(policy domain.RoutingPolicy) bool { return policy.Revision == revision })
	if i < 0 {
		return domain.RoutingPolicy{}, fmt.Errorf("routing policy revision %d was never set", revision)
	}
	return policies[i], nil
}

func submittedLineBacked(recorded []domain.TaskLineChoice, line domain.TaskLine) error {
	if line.Version != 1 {
		return errors.New("a submission sets only a role's first version")
	}
	i := slices.IndexFunc(recorded, func(choice domain.TaskLineChoice) bool { return choice.Role == line.Role })
	if i < 0 {
		return errors.New("that command's record names no agent for this role")
	}
	if !recorded[i].Same(line.Choice()) {
		return errors.New("that command's record names another agent for this role")
	}
	return nil
}

func (s AgentSelection) validate() error {
	switch {
	case !contentaddr.Valid(string(s.LineupRevision)):
		return fmt.Errorf("agent selection lineup revision %q is not canonical", s.LineupRevision)
	case s.Launch == nil:
		return errors.New("agent selection has no launch source")
	case len(s.EffectiveEgress) == 0 && len(s.VendorEffectiveEgress) == 0:
		return errors.New("agent selection has no effective egress")
	case s.AttemptBudget <= 0:
		return errors.New("agent selection attempt budget is not positive")
	case s.ExpiryMargin < 0:
		return errors.New("agent selection expiry margin is negative")
	}
	return nil
}

func (s AgentSelection) CheckRole(
	ctx context.Context, st *store.Store, role domain.RoleName, class domain.RunnerBackendClass,
	promptDigest domain.Digest, at time.Time,
) (domain.AdmissionAgentBinding, error) {
	if err := s.validate(); err != nil {
		return domain.AdmissionAgentBinding{}, err
	}
	resolved, err := resolveAgentAdmission(ctx, st, s, "", role, class, promptDigest, at)
	return resolved.binding, err
}

type agentAdmission struct {
	binding    domain.AdmissionAgentBinding
	selection  domain.AgentSelection
	adapter    domain.AdapterFragment
	route      domain.RouteFragment
	launch     domain.LaunchSpec
	stage      domain.StageName
	enrollment domain.ClientEnrollment
	generation domain.EnrollmentGeneration
	identity   domain.AuthIdentity
}

func wardRole(
	run domain.Run, stage domain.Stage, invocationID domain.InvocationID,
) (domain.RoleName, bool) {
	switch {
	case stage.ID == specificationStageID(run.ID) && stage.Name == specificationStageName:
		return domain.RoleSpecifier, true
	case stage.Name != productionStageName:
		return "", false
	}
	if _, remediation := remediationRoundForInvocation(run.ID, invocationID); remediation ||
		stage.ID == operatorFeedbackStageID(invocationID) {
		return domain.RoleRemediator, true
	}
	return domain.RoleImplementer, true
}

func resolveAgentAdmission(
	ctx context.Context, st *store.Store, selection AgentSelection, runID domain.RunID, role domain.RoleName,
	class domain.RunnerBackendClass, promptDigest domain.Digest, admittedAt time.Time,
) (agentAdmission, error) {
	return resolveAgentAdmissionOn(
		ctx, st, selection, runID, role, class, promptDigest, admittedAt, domain.DaemonHostID)
}

func resolveAgentAdmissionOn(
	ctx context.Context, st *store.Store, selection AgentSelection, runID domain.RunID, role domain.RoleName,
	class domain.RunnerBackendClass, promptDigest domain.Digest, admittedAt time.Time, host domain.ExecutionHostID,
) (agentAdmission, error) {
	var refused domain.AdmissionRefusal
	refuse := func(check domain.AdmissionCheck, format string, args ...any) (agentAdmission, error) {
		refused.Check = check
		return agentAdmission{}, &AgentAdmissionRefusal{Refusal: refused, err: fmt.Errorf(
			"role %s: %s: %w", role, fmt.Sprintf(format, args...), ErrAgentNotAdmissible)}
	}
	stage, ok := role.Stage()
	if !ok {
		return refuse(domain.AdmissionCheckAgentRole, "it is not a ward role")
	}
	launch, err := selection.Launch(role)
	if err != nil {
		return refuse(domain.AdmissionCheckAgentLaunch, "launch: %v", err)
	}
	refused.LaunchStage, refused.LaunchDigest = &launch.Stage, &launch.Digest
	proofClass, ok := class.AdapterProofClass()
	if !ok {
		return refuse(domain.AdmissionCheckAgentLaunchCoverage, "runner class %q runs no agent launch", class)
	}
	var provedLaunch *domain.StageName
	if proofClass == domain.BackendCordonedHostProcess {
		provedLaunch = &launch.Stage
	}

	var (
		agent       RoleAgent
		adapter     domain.AdapterFragment
		conformance domain.AdapterConformance
		proved      bool
	)
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if runID == "" {
			agent, err = resolveRole(ctx, tx, selection.Tree, role, host)
		} else {
			agent, err = resolveAttemptRole(ctx, tx, selection.Tree, runID, role, host)
		}
		if err != nil {
			return err
		}
		if agent.Enrollment.AuthMethod.SignsInPerHost() {
			if err := tx.RequireAntigravitySignIn(
				ctx, agent.Enrollment.ID, host, agent.Generation.Ordinal); err != nil {
				return err
			}
		}
		if adapter, err = selection.Tree.AdapterForLaunch(
			agent.Enrollment.HarnessClient, launch, agent.Line.Names.Effort,
		); err != nil {
			return hideCause(agent.label, "no one adapter launches its selection", err)
		}
		conformance, proved, err = tx.LatestAdapterConformance(ctx, adapter.Digest, proofClass, provedLaunch)
		return err
	})
	if err != nil {
		refused.Check = domain.AdmissionCheckAgentResolution
		refused.Agent = agent.refusalAgent()
		if errors.Is(err, domain.ErrGenerationIntegrityMarked) {
			refused.Check = domain.AdmissionCheckGenerationIntegrityMarked
		} else {
			refused.Unserved = unservedPart(err, agent)
		}
		return agentAdmission{}, &AgentAdmissionRefusal{
			Refusal: refused, err: fmt.Errorf("role %s: %w: %w", role, err, ErrAgentNotAdmissible),
		}
	}
	refused.Agent = agent.refusalAgent()
	if check, err := checkCodexWriterJoin(role, agent, adapter, launch); err != nil {
		return refuse(check, "%v", err)
	}
	if err := checkCodexWriterClass(agent, launch, class); err != nil {
		return refuse(domain.AdmissionCheckAgentLaunchCoverage, "%v", err)
	}
	if err := checkCodexWriterHost(agent, launch, host); err != nil {
		refused.Check = domain.AdmissionCheckAgentLaunchCoverage
		return agentAdmission{}, &AgentAdmissionRefusal{
			Refusal: refused,
			err:     fmt.Errorf("role %s: %w: %w", role, err, ErrAgentNotAdmissible),
		}
	}
	enrollment, generation := agent.Enrollment, agent.Generation
	if agent.Line.PromptDigest != promptDigest {
		return refuse(domain.AdmissionCheckAgentPrompt, "the lineup selects prompt %s, the attempt runs %s", agent.Line.PromptDigest, promptDigest)
	}
	if !proved {
		return refuse(domain.AdmissionCheckAgentLaunchCoverage,
			"adapter %s has no conformance record for the %s launch under %s", adapter.Digest, launch.Stage, proofClass)
	}
	if err := domain.ValidateAdapterLaunchCoverage(conformance, adapter.Digest, class, launch); err != nil {
		return refuse(domain.AdmissionCheckAgentLaunchCoverage, "%v", err)
	}
	selected, err := agent.Select(adapter)
	if err != nil {
		refused.Unserved = unservedPart(err, agent)
		return refuse(domain.AdmissionCheckAgentResolution, "%v", err)
	}
	agent = selected
	refused.Agent = agent.refusalAgent()
	deadline := admittedAt.Add(selection.AttemptBudget)
	if err := domain.ValidateGenerationExpiryMargin(enrollment, generation, deadline, selection.ExpiryMargin); err != nil {
		return refuse(domain.AdmissionCheckAgentCredentialExpiry, "%v", err)
	}
	egress := selection.egressFor(adapter.Vendor)
	if len(egress) == 0 {
		return refuse(domain.AdmissionCheckAgentEgressAuthority, "no effective egress is configured for vendor %s", adapter.Vendor)
	}
	for _, authority := range egress {
		if !slices.Contains(agent.Route.InferenceAuthorities, authority) {
			return refuse(domain.AdmissionCheckAgentEgressAuthority, "provider endpoint %q is outside the route's inference authorities", authority)
		}
	}
	binding, err := selectionBinding(agent, launch, selection.LineupRevision, egress)
	if err != nil {
		return refuse(domain.AdmissionCheckAgentSnapshot, "%v", err)
	}
	return agentAdmission{
		binding: binding, selection: agent.Selection, adapter: agent.Adapter, route: agent.Route,
		launch: launch, stage: stage,
		enrollment: enrollment, generation: generation, identity: agent.Identity,
	}, nil
}

func selectionBinding(
	agent RoleAgent, launch domain.LaunchSpec, lineupRevision domain.Digest, egress []string,
) (domain.AdmissionAgentBinding, error) {
	selection, adapter := agent.Selection, agent.Adapter
	treatment, err := domain.SelectionTreatmentDigest(agent.Route, adapter, launch.Digest, selection)
	if err != nil {
		return domain.AdmissionAgentBinding{}, err
	}
	digest, volume, err := domain.AdmissionStoreBinding(agent.Enrollment.AuthMethod, agent.Generation)
	if err != nil {
		return domain.AdmissionAgentBinding{}, err
	}
	model, nativeEffort := selection.LaunchValues(adapter.ClientKind)
	source, record := agent.SelectionSource()
	return domain.AdmissionAgentBinding{
		AgentDigest: selection.Digest, LaunchDigest: launch.Digest, TreatmentDigest: treatment,
		LineupRevision: lineupRevision,
		EnrollmentID:   agent.Enrollment.ID, EnrollmentGeneration: agent.Generation.Ordinal,
		StoreManifestDigest: digest, AuthStoreVolume: volume,
		EffectiveEgress: slices.Clone(egress),
		RouteModelID:    model, NativeEffort: nativeEffort,
		SelectionSource: source, SelectionRecordID: record,
		SelectionDigest: selection.Digest, SelectionModelID: selection.ModelID, SelectionEffort: selection.Effort,
		HarnessClient: adapter.ClientKind, LineageGroup: domain.LineageGroupOf(adapter.ClientKind, selection.ModelID),
		CostOwner: agent.Identity.CostOwner,
	}, nil
}

func readCatalog(
	ctx context.Context, tx *store.ReadTx, id domain.ClientEnrollmentID,
) (*domain.DiscoveredModelCatalog, error) {
	catalog, err := tx.GetDiscoveredModelCatalog(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &catalog, nil
}
