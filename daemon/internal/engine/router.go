package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const routerSetByPrefix = "router:"

func routerSetBy(taskID domain.TaskID) string { return routerSetByPrefix + string(taskID) }

type routeCandidate struct {
	enrollment domain.ClientEnrollmentID
	pool       domain.UsagePoolID
	selection  domain.TaskLineSelection
}

func (s AgentSelection) routeBeforeAdmission(
	ctx context.Context, st *store.Store, runID domain.RunID, role domain.RoleName, now time.Time,
) error {
	if runID != "" && role.TaskLineEligible() {
		var carded bool
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			_, carded, err = attemptCard(ctx, tx, runID, role)
			return err
		}); err == nil && carded {
			return nil
		}
	}
	if err := s.routeTask(ctx, st, runID, role, now); err != nil {
		return err
	}
	return s.requireRoutedPoolOpen(ctx, st, runID, role, now)
}

func (s AgentSelection) routeTask(
	ctx context.Context, st *store.Store, runID domain.RunID, role domain.RoleName, now time.Time,
) error {
	if runID == "" || !role.TaskLineEligible() {
		return nil
	}
	var inputs []domain.TaskLineInput
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		inputs, err = s.planRoute(ctx, tx, runID, role, now)
		return err
	}); err != nil || len(inputs) == 0 {
		return err
	}
	return st.Write(ctx, func(tx *store.WriteTx) error {
		inputs, err := s.planRoute(ctx, &tx.ReadTx, runID, role, now)
		if err != nil || len(inputs) == 0 {
			return err
		}
		_, err = tx.RecordRouterTaskLines(ctx, inputs[0].TaskID, inputs, now)
		return err
	})
}

func (s AgentSelection) planRoute(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, role domain.RoleName, now time.Time,
) ([]domain.TaskLineInput, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if run.TaskID == "" {
		return nil, nil
	}
	lines, err := tx.TaskLines(ctx, run.TaskID)
	if err != nil {
		return nil, err
	}
	lined := make(map[domain.RoleName]bool, len(lines))
	var specifierHead domain.TaskLine
	for _, line := range lines {
		if line.Source == domain.TaskLineSourceRouter {
			return nil, nil
		}
		lined[line.Role] = true
		if line.Role == domain.RoleSpecifier {
			specifierHead = line
		}
	}
	escalated := false
	if role == domain.RoleSpecifier && specifierHead.Source == domain.TaskLineSourceTriage {
		if escalated, err = taskEscalated(ctx, tx, run.TaskID); err != nil {
			return nil, err
		}
		lined[role] = !escalated
	}
	if lined[role] {
		return nil, nil
	}
	policy, found, err := policyInEffect(ctx, tx, now)
	if err != nil || !found {
		return nil, err
	}
	if _, ordered := policyRole(policy, role); !ordered {
		return nil, nil
	}
	if lineup, err := admittedThroughLineup(ctx, tx, run.TaskID, policy); err != nil || lineup {
		return nil, err
	}
	candidates, err := s.routeCandidates(ctx, tx, policy)
	if err != nil {
		return nil, err
	}
	order := candidates[role]
	if escalated {
		if order, err = s.escalatedOrder(ctx, tx, roleOrder(policy, role)); err != nil || len(order) == 0 {
			return nil, err
		}
	}
	choice, err := pickRoute(ctx, tx, policy, order, now)
	if err != nil || choice == nil {
		return nil, err
	}
	provenance := &choice.provenance
	lined[role] = true
	routed := append([]routedLine{{role: role, selection: choice.candidate.selection}},
		routerLinesForPool(policy, candidates, choice.candidate.pool, lined)...)
	inputs := make([]domain.TaskLineInput, 0, len(routed))
	for _, line := range routed {
		inputs = append(inputs, domain.TaskLineInput{
			TaskID: run.TaskID, Role: line.role, Selection: &line.selection,
			Source: domain.TaskLineSourceRouter, SetBy: routerSetBy(run.TaskID), Provenance: provenance,
		})
	}
	return inputs, nil
}

func taskEscalated(ctx context.Context, tx *store.ReadTx, taskID domain.TaskID) (bool, error) {
	record, found, err := tx.GetTaskTriage(ctx, taskID)
	return found && record.Escalated, err
}

func (s AgentSelection) escalatedOrder(
	ctx context.Context, tx *store.ReadTx, order []domain.ClientEnrollmentID,
) ([]routeCandidate, error) {
	lineup, err := s.Tree.ResolveLineup()
	if err != nil {
		return nil, nil
	}
	var counterparts []routeCandidate
	for _, enrollment := range order {
		counterpart, ok := lineup.EscalatedCounterpart(domain.RoleSpecifier, string(enrollment))
		if !ok {
			continue
		}
		candidate, ok, err := resolveRouteCandidate(ctx, tx, counterpart.TaskLineSelection())
		if err != nil {
			return nil, err
		}
		if ok {
			counterparts = append(counterparts, candidate)
		}
	}
	return counterparts, nil
}

func policyInEffect(ctx context.Context, tx *store.ReadTx, now time.Time) (domain.RoutingPolicy, bool, error) {
	current, err := tx.CurrentRoutingPolicy(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return domain.RoutingPolicy{}, false, nil
	}
	if err != nil {
		return domain.RoutingPolicy{}, false, err
	}
	if !current.SetAt.After(now) {
		return current, true, nil
	}
	revisions, err := tx.RoutingPolicyRevisions(ctx)
	if err != nil {
		return domain.RoutingPolicy{}, false, err
	}
	for _, policy := range slices.Backward(revisions) {
		if !policy.SetAt.After(now) {
			return policy, true, nil
		}
	}
	return domain.RoutingPolicy{}, false, nil
}

func policyRole(policy domain.RoutingPolicy, role domain.RoleName) (domain.RoutingPolicyRole, bool) {
	i := slices.IndexFunc(policy.Roles, func(r domain.RoutingPolicyRole) bool { return r.Role == role })
	if i < 0 {
		return domain.RoutingPolicyRole{}, false
	}
	return policy.Roles[i], true
}

func roleOrder(policy domain.RoutingPolicy, role domain.RoleName) []domain.ClientEnrollmentID {
	ordered, ok := policyRole(policy, role)
	if !ok || ordered.AgentsForm() {
		return nil
	}
	return ordered.Enrollments
}

func admittedThroughLineup(
	ctx context.Context, tx *store.ReadTx, taskID domain.TaskID, policy domain.RoutingPolicy,
) (bool, error) {
	ordered := func(role domain.RoleName) bool {
		_, ok := policyRole(policy, role)
		return ok
	}
	runIDs, err := tx.TaskRunIDs(ctx, taskID)
	if err != nil {
		return false, err
	}
	for _, runID := range runIDs {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return false, err
		}
		executions, err := tx.ListRunExecutionAdmissionRecords(ctx, runID)
		if err != nil {
			return false, err
		}
		for _, admission := range executions {
			if admission.AgentBinding == nil ||
				admission.AgentBinding.SelectionSource != domain.AgentSelectionSourceLineup {
				continue
			}
			index := slices.IndexFunc(run.Stages, func(stage domain.Stage) bool { return stage.ID == admission.StageID })
			if index < 0 {
				return true, nil
			}
			if role, ok := wardRole(run, run.Stages[index], admission.InvocationID); !ok || ordered(role) {
				return true, nil
			}
		}
		reviews, err := tx.ListRunReviewAdmissions(ctx, runID)
		if err != nil {
			return false, err
		}
		for _, admission := range reviews {
			if ordered(admission.Role) &&
				admission.AgentBinding.SelectionSource == domain.AgentSelectionSourceLineup {
				return true, nil
			}
		}
	}
	return false, nil
}

func (s AgentSelection) routeCandidates(
	ctx context.Context, tx *store.ReadTx, policy domain.RoutingPolicy,
) (map[domain.RoleName][]routeCandidate, error) {
	candidates := map[domain.RoleName][]routeCandidate{}
	for _, role := range policy.Roles {
		line, err := lineupLine(s.Tree, role.Role)
		if err != nil {
			continue
		}
		for _, enrollment := range roleOrder(policy, role.Role) {
			selection := line.TaskLineSelection()
			selection.EnrollmentID = enrollment
			candidate, ok, err := resolveRouteCandidate(ctx, tx, selection)
			if err != nil {
				return nil, err
			}
			if ok {
				candidates[role.Role] = append(candidates[role.Role], candidate)
			}
		}
	}
	return candidates, nil
}

func resolveRouteCandidate(
	ctx context.Context, tx *store.ReadTx, selection domain.TaskLineSelection,
) (routeCandidate, bool, error) {
	enrollment, err := tx.GetClientEnrollment(ctx, selection.EnrollmentID)
	if errors.Is(err, store.ErrNotFound) {
		return routeCandidate{}, false, nil
	}
	if err != nil {
		return routeCandidate{}, false, err
	}
	identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
	if errors.Is(err, store.ErrNotFound) {
		return routeCandidate{}, false, nil
	}
	if err != nil {
		return routeCandidate{}, false, err
	}
	if !identity.Enabled || domain.ValidateEnrollmentIdentityBinding(identity, enrollment) != nil {
		return routeCandidate{}, false, nil
	}
	catalog, err := readCatalog(ctx, tx, enrollment.ID)
	if err != nil {
		return routeCandidate{}, false, err
	}
	if domain.SelectionServed(enrollment.HarnessClient, catalog, selection.ModelID, selection.Effort) != nil {
		return routeCandidate{}, false, nil
	}
	return routeCandidate{enrollment: enrollment.ID, pool: identity.EffectiveUsagePool(), selection: selection}, true, nil
}

func lineRoute(ctx context.Context, tx *store.ReadTx, line domain.TaskLine) (routeCandidate, bool, error) {
	selection, err := lineSelection(line)
	if err != nil {
		return routeCandidate{}, false, nil
	}
	return resolveRouteCandidate(ctx, tx, selection)
}

func lineSelection(line domain.TaskLine) (domain.TaskLineSelection, error) {
	if line.Encoding == domain.TaskLineEncodingV1 {
		return domain.TaskLineSelection{}, legacyTaskLine(line)
	}
	if line.Selection == nil {
		return domain.TaskLineSelection{}, fmt.Errorf("task line %s selects nothing: %w",
			line.ID, domain.ErrInvalidTaskLineSelection)
	}
	return *line.Selection, nil
}

const weeklyWindowLength = 7 * 24 * time.Hour

type poolRecords map[domain.UsagePoolID]*domain.PoolUsageObservation

func (r poolRecords) get(ctx context.Context, tx *store.ReadTx, pool domain.UsagePoolID) (*domain.PoolUsageObservation, error) {
	if record, ok := r[pool]; ok {
		return record, nil
	}
	record, err := tx.GetPoolUsageObservation(ctx, pool)
	if errors.Is(err, store.ErrNotFound) {
		r[pool] = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r[pool] = &record
	return &record, nil
}

func poolMarks(
	ctx context.Context, tx *store.ReadTx, pool domain.UsagePoolID, model string, now time.Time,
) ([]domain.ExhaustedMark, error) {
	record, err := poolRecords{}.get(ctx, tx, pool)
	if err != nil || record == nil {
		return nil, err
	}
	return record.ExhaustedMarksForModel(model, now), nil
}

func weeklyReading(
	record *domain.PoolUsageObservation, model string, now time.Time,
) (domain.TaskLineRankingReading, bool) {
	if record == nil {
		return domain.TaskLineRankingReading{}, false
	}
	applies := record.WindowsForModel(model)
	var best *domain.WindowReading
	for i, reading := range record.Windows {
		if reading.Length == nil || *reading.Length != weeklyWindowLength ||
			reading.ResetsAt == nil || !reading.ResetsAt.After(now) || !slices.Contains(applies, reading.Window) {
			continue
		}
		if best == nil || reading.ResetsAt.Before(*best.ResetsAt) {
			best = &record.Windows[i]
		}
	}
	if best == nil {
		return domain.TaskLineRankingReading{}, false
	}
	return domain.TaskLineRankingReading{
		Pool: record.Pool, Window: best.Window, ResetsAt: best.ResetsAt.UTC(), ObservedAt: best.ObservedAt.UTC(),
	}, true
}

type rankedCandidate struct {
	routeCandidate
	tier  domain.TaskLineSelectionTier
	marks []domain.ExhaustedMark
}

func rankRoute(
	ctx context.Context, tx *store.ReadTx, policy domain.RoutingPolicy, order []routeCandidate, now time.Time,
) ([]rankedCandidate, []domain.TaskLineRankingReading, error) {
	records := poolRecords{}
	var (
		agents []rankedCandidate
		pools  []domain.UsagePoolID
	)
	for _, candidate := range order {
		record, err := records.get(ctx, tx, candidate.pool)
		if err != nil {
			return nil, nil, err
		}
		agent := rankedCandidate{routeCandidate: candidate, tier: domain.TaskLineSelectionPolicyOrder}
		if record != nil {
			agent.marks = record.ExhaustedMarksForModel(candidate.selection.ModelID, now)
		}
		agents = append(agents, agent)
		if !slices.Contains(pools, candidate.pool) {
			pools = append(pools, candidate.pool)
		}
	}
	readings := []domain.TaskLineRankingReading{}
	for _, pool := range pools {
		if policy.DrainFirstAccount != nil && pool == *policy.DrainFirstAccount {
			continue
		}
		first := agents[slices.IndexFunc(agents, func(a rankedCandidate) bool { return a.pool == pool })]
		if reading, ok := weeklyReading(records[pool], first.selection.ModelID, now); ok {
			readings = append(readings, reading)
		}
	}
	slices.SortStableFunc(readings, func(a, b domain.TaskLineRankingReading) int {
		return a.ResetsAt.Compare(b.ResetsAt)
	})
	rank := func(agent rankedCandidate) int {
		if policy.DrainFirstAccount != nil && agent.pool == *policy.DrainFirstAccount {
			return -1
		}
		if i := slices.IndexFunc(readings, func(r domain.TaskLineRankingReading) bool { return r.Pool == agent.pool }); i >= 0 {
			return i
		}
		return len(readings)
	}
	for i := range agents {
		switch rank(agents[i]) {
		case -1:
			agents[i].tier = domain.TaskLineSelectionDrainFirstAccount
		case len(readings):
		default:
			agents[i].tier = domain.TaskLineSelectionSoonestReset
		}
	}
	slices.SortStableFunc(agents, func(a, b rankedCandidate) int { return rank(a) - rank(b) })
	return agents, readings, nil
}

type routeChoice struct {
	candidate  routeCandidate
	provenance domain.TaskLineProvenance
}

func pickRoute(
	ctx context.Context, tx *store.ReadTx, policy domain.RoutingPolicy, order []routeCandidate, now time.Time,
) (*routeChoice, error) {
	agents, readings, err := rankRoute(ctx, tx, policy, order, now)
	if err != nil || len(agents) == 0 {
		return nil, err
	}
	choice := func(agent rankedCandidate, ahead []rankedCandidate) *routeChoice {
		c := &routeChoice{candidate: agent.routeCandidate, provenance: domain.TaskLineProvenance{
			PolicyRevision: policy.Revision, Tier: agent.tier, Pool: agent.pool, RankedBy: readings,
		}}
		if len(ahead) > 0 && agent.tier != domain.TaskLineSelectionDrainFirstAccount {
			first, mark := ahead[0], ahead[0].marks[0]
			c.provenance.PassedOver = &domain.TaskLinePassedOverMark{
				Enrollment: first.enrollment, Pool: first.pool, Window: mark.Window, Source: mark.Source,
				MarkedAt: mark.SetAt.UTC(), ResetsAt: utcPtr(mark.ResetsAt),
			}
		}
		return c
	}
	var hold *domain.QuotaWindowHold
	for i, agent := range agents {
		if len(agent.marks) == 0 {
			return choice(agent, agents[:i]), nil
		}
		if free, ok := heldUntil(agent.marks); ok && (hold == nil || free.ResetsAt.Before(*hold.ResetsAt)) {
			hold = &domain.QuotaWindowHold{Pool: agent.pool, ExhaustedMark: free}
		}
	}
	if hold != nil {
		return nil, &QuotaWindowExhaustedError{Hold: *hold}
	}
	return choice(agents[0], nil), nil
}

func utcPtr(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	return new(at.UTC())
}

func heldUntil(marks []domain.ExhaustedMark) (domain.ExhaustedMark, bool) {
	marks = slices.DeleteFunc(slices.Clone(marks), func(mark domain.ExhaustedMark) bool { return mark.ResetsAt == nil })
	if len(marks) == 0 {
		return domain.ExhaustedMark{}, false
	}
	return slices.MaxFunc(marks, compareResets), true
}

func compareResets(a, b domain.ExhaustedMark) int { return a.ResetsAt.Compare(*b.ResetsAt) }

type routedLine struct {
	role      domain.RoleName
	selection domain.TaskLineSelection
}

func routerLinesForPool(
	policy domain.RoutingPolicy, candidates map[domain.RoleName][]routeCandidate, pool domain.UsagePoolID,
	skip map[domain.RoleName]bool,
) []routedLine {
	var lines []routedLine
	for _, role := range policy.Roles {
		if skip[role.Role] {
			continue
		}
		ordered := candidates[role.Role]
		if i := slices.IndexFunc(ordered, func(c routeCandidate) bool { return c.pool == pool }); i >= 0 {
			lines = append(lines, routedLine{role: role.Role, selection: ordered[i].selection})
		}
	}
	return lines
}

func (s AgentSelection) requireRoutedPoolOpen(
	ctx context.Context, st *store.Store, runID domain.RunID, role domain.RoleName, now time.Time,
) error {
	if runID == "" || !role.TaskLineEligible() {
		return nil
	}
	return st.Read(ctx, func(tx *store.ReadTx) error {
		line, found, err := RunTaskLine(ctx, tx, s.Tree, runID, role)
		if err != nil || !found || !line.Source.CarriesProvenance() {
			return nil
		}
		candidate, ok, err := lineRoute(ctx, tx, line)
		if err != nil || !ok {
			return err
		}
		marks, err := poolMarks(ctx, tx, candidate.pool, candidate.selection.ModelID, now)
		if err != nil {
			return err
		}
		mark, held := heldUntil(marks)
		if !held {
			return nil
		}
		return fmt.Errorf("task line %s: %w", line.ID,
			&QuotaWindowExhaustedError{Hold: domain.QuotaWindowHold{Pool: candidate.pool, ExhaustedMark: mark}})
	})
}
