package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"modernc.org/sqlite"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const ExecutionMonitorVersion = "freeside-execution-monitor-v1"

type MonitoredExecution string

const (
	MonitoredExecutionAvailable   MonitoredExecution = "available"
	MonitoredExecutionStarting    MonitoredExecution = "starting"
	MonitoredExecutionUpdating    MonitoredExecution = "updating"
	MonitoredExecutionStopped     MonitoredExecution = "stopped"
	MonitoredExecutionUnavailable MonitoredExecution = "unavailable"
	MonitoredExecutionUnknown     MonitoredExecution = "unknown"
)

var AllMonitoredExecutions = []MonitoredExecution{
	MonitoredExecutionAvailable, MonitoredExecutionStarting, MonitoredExecutionUpdating,
	MonitoredExecutionStopped, MonitoredExecutionUnavailable, MonitoredExecutionUnknown,
}

func (e MonitoredExecution) valid() bool {
	switch e {
	case MonitoredExecutionAvailable, MonitoredExecutionStarting, MonitoredExecutionUpdating,
		MonitoredExecutionStopped, MonitoredExecutionUnavailable, MonitoredExecutionUnknown:
		return true
	default:
		return false
	}
}

type MonitoredReview string

const (
	MonitoredReviewAvailable  MonitoredReview = "available"
	MonitoredReviewBlocked    MonitoredReview = "blocked"
	MonitoredReviewNotChecked MonitoredReview = "not_checked"
	MonitoredReviewUnknown    MonitoredReview = "unknown"
)

var AllMonitoredReviews = []MonitoredReview{
	MonitoredReviewAvailable, MonitoredReviewBlocked, MonitoredReviewNotChecked, MonitoredReviewUnknown,
}

func (r MonitoredReview) valid() bool {
	switch r {
	case MonitoredReviewAvailable, MonitoredReviewBlocked, MonitoredReviewNotChecked, MonitoredReviewUnknown:
		return true
	default:
		return false
	}
}

type ExecutionMonitorReport struct {
	Version   string             `json:"version"`
	AsOf      time.Time          `json:"as_of"`
	Execution MonitoredExecution `json:"execution"`
	Review    MonitoredReview    `json:"review"`
}

const executionMonitorFreshness = time.Minute

func (r ExecutionMonitorReport) Validate(now time.Time) error {
	if r.Version != ExecutionMonitorVersion {
		return errors.New("execution monitor: unexpected report version")
	}
	if !r.Execution.valid() || !r.Review.valid() {
		return errors.New("execution monitor: unexpected report value")
	}
	if age := now.Sub(r.AsOf).Abs(); r.AsOf.IsZero() || age > executionMonitorFreshness {
		return errors.New("execution monitor: the report is not current")
	}
	return nil
}

type ExecutionMonitor struct {
	store     *store.Store
	now       func() time.Time
	bindings  *StartupBindings
	hostProof func(context.Context) error
}

func (m *ExecutionMonitor) Report(ctx context.Context) ExecutionMonitorReport {
	now := m.now().UTC()
	checking := m.bindings.checks.running.Load()
	claude := m.bindings.claude.Load()
	report := ExecutionMonitorReport{
		Version: ExecutionMonitorVersion, AsOf: now,
		Execution: MonitoredExecutionUnknown, Review: MonitoredReviewNotChecked,
	}
	holds, err := readExecutionHolds(ctx, m.store)
	if err == nil {
		report.Execution = holds.execution(ctx, m.store, checking, claude, now)
	}
	if !checking && claude != nil && claude.served.OperatingMode == domain.ModeUnattended {
		report.Review = requiredReviewOf(claude, m.hostProof).check(ctx, m.store, now)
	}
	return report
}

type executionHolds struct {
	stopped    bool
	crashLoop  bool
	replacing  bool
	gateClosed bool
}

func readExecutionHolds(ctx context.Context, st *store.Store) (executionHolds, error) {
	var holds executionHolds
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		pause, err := tx.ExecutionPause(ctx)
		if err != nil {
			return err
		}
		gate, err := tx.UnattendedOperationGate(ctx)
		if err != nil {
			return err
		}
		if holds.crashLoop, err = tx.CrashLoopHoldInForce(ctx); err != nil {
			return err
		}
		drain, err := tx.UpdateDrainInForce(ctx)
		if err != nil {
			return err
		}
		adoption, adopting, err := tx.ActiveCordonAdoption(ctx)
		if err != nil {
			return err
		}
		holds.stopped = pause != nil || gate.OperatorStop != nil
		holds.replacing = drain != nil || adopting && adoption.State.HoldsNewWork()
		holds.gateClosed = len(gate.Blocking) != 0
		return nil
	})
	if err != nil {
		return executionHolds{}, fmt.Errorf("read execution holds: %w", err)
	}
	return holds, nil
}

func (h executionHolds) execution(
	ctx context.Context, st *store.Store, checking bool, claude *ClaudeComposition, now time.Time,
) MonitoredExecution {
	switch {
	case h.stopped:
		return MonitoredExecutionStopped
	case checking:
		return MonitoredExecutionStarting
	case h.crashLoop:
		return MonitoredExecutionUnavailable
	case h.replacing:
		return MonitoredExecutionUpdating
	case claude == nil || h.gateClosed:
		return MonitoredExecutionUnavailable
	}
	switch err := writersAdmissible(ctx, st, claude, now); {
	case err == nil:
		return MonitoredExecutionAvailable
	case indeterminate(ctx, st, err):
		return MonitoredExecutionUnknown
	}
	return MonitoredExecutionUnavailable
}

func writersAdmissible(ctx context.Context, st *store.Store, claude *ClaudeComposition, now time.Time) error {
	if err := claude.selectionGate.admit(ctx); err != nil {
		return err
	}
	hasCodexCLI := claude.cordon != nil && claude.cordon.Backend.HasCodexCLI()
	var dependsOnRoute error
	for role, prompt := range map[domain.RoleName]domain.Digest{
		domain.RoleSpecifier:   claude.specificationPromptPackage,
		domain.RoleImplementer: claude.env.PromptPackageDigest,
		domain.RoleRemediator:  claude.remediationPromptPackage,
	} {
		err := checkRoutedAgents(ctx, st, claude.env.Agents.Tree, role, func(tree agenttree.Tree) error {
			agents := *claude.env.Agents
			agents.Tree = tree
			binding, err := agents.CheckRole(ctx, st, role, domain.BackendCordonedHostProcess, prompt, now)
			if err != nil {
				return err
			}
			return codexWriterLaunchable(ctx, st, binding.EnrollmentID, hasCodexCLI)
		})
		switch {
		case errors.Is(err, errAdmissionDependsOnRoute):
			dependsOnRoute = err
		case err != nil:
			return err
		}
	}
	return dependsOnRoute
}

var errAdmissionDependsOnRoute = errors.New("some routed subscriptions are refused and others are not")

func checkRoutedAgents(
	ctx context.Context, st *store.Store, tree agenttree.Tree, role domain.RoleName, check func(agenttree.Tree) error,
) error {
	routed, err := routedTrees(ctx, st, tree, role)
	if err != nil {
		return err
	}
	if len(routed) == 0 {
		return check(tree)
	}
	var refusals []error
	for _, tree := range routed {
		if err := check(tree); err != nil {
			refusals = append(refusals, err)
		}
	}
	if len(refusals) != 0 && len(refusals) != len(routed) {
		refusals = append(refusals, errAdmissionDependsOnRoute)
	}
	return errors.Join(refusals...)
}

func routedTrees(
	ctx context.Context, st *store.Store, tree agenttree.Tree, role domain.RoleName,
) ([]agenttree.Tree, error) {
	line := slices.IndexFunc(tree.Lineup, func(l agenttree.LineupLine) bool { return l.Key == string(role) })
	if line < 0 {
		return nil, nil
	}
	var trees []agenttree.Tree
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		policy, err := tx.CurrentRoutingPolicy(ctx)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, ordered := range policy.Roles {
			if ordered.Role != role {
				continue
			}
			for _, id := range ordered.Enrollments {
				routed := tree
				routed.Lineup = slices.Clone(tree.Lineup)
				names := &routed.Lineup[line].Selection.Names
				names.Enrollment = string(id)
				routable, err := selectionRoutable(ctx, tx, *names)
				if err != nil {
					return err
				}
				if routable {
					trees = append(trees, routed)
				}
			}
		}
		return nil
	})
	return trees, err
}

func selectionRoutable(ctx context.Context, tx *store.ReadTx, names domain.AgentSelectionNames) (bool, error) {
	enrollment, err := tx.GetClientEnrollment(ctx, domain.ClientEnrollmentID(names.Enrollment))
	if err != nil {
		return false, ignoreNotFound(err)
	}
	identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
	if err != nil {
		return false, ignoreNotFound(err)
	}
	if !identity.Enabled || domain.ValidateEnrollmentIdentityBinding(identity, enrollment) != nil {
		return false, nil
	}
	var discovered *domain.DiscoveredModelCatalog
	catalog, err := tx.GetDiscoveredModelCatalog(ctx, enrollment.ID)
	if err == nil {
		discovered = &catalog
	} else if err := ignoreNotFound(err); err != nil {
		return false, err
	}
	return domain.SelectionServed(enrollment.HarnessClient, discovered, names.Model, names.Effort) == nil, nil
}

func ignoreNotFound(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

func codexWriterLaunchable(
	ctx context.Context, st *store.Store, id domain.ClientEnrollmentID, hasCodexCLI bool,
) error {
	var enrollment domain.ClientEnrollment
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		enrollment, err = tx.GetClientEnrollment(ctx, id)
		return err
	}); err != nil {
		return err
	}
	if enrollment.HarnessClient != domain.HarnessClientCodexCLI {
		return nil
	}
	if !hasCodexCLI {
		return errors.New("no Codex CLI is pinned for a cordoned writer")
	}
	return codexSignedIn(ctx, st, enrollment.AuthIdentityID)
}

func codexSignedIn(ctx context.Context, st *store.Store, identity domain.AuthIdentityID) error {
	return credential.CheckCodexAuthReenrollment(ctx, credential.NewCodexAuthStore(st, time.Now),
		credential.CodexAuthLaunch{AuthMode: runnerio.CodexAuthSubscription, AuthIdentityID: identity})
}

type requiredReview struct {
	provider  reviewjournal.RoutedReviewProvider
	authMode  runnerio.CodexAuthMode
	identity  domain.AuthIdentityID
	egress    []string
	tree      agenttree.Tree
	clis      cordonedReviewCLIs
	hostProof func(context.Context) error
}

func requiredReviewOf(claude *ClaudeComposition, hostProof func(context.Context) error) requiredReview {
	provider := claude.served.ReviewProvider
	review := requiredReview{
		provider: provider, authMode: claude.served.ReviewAuthMode,
		identity: claude.served.ReviewAuthIdentityID, egress: RoutedReviewEndpoints(provider, claude.served.ReviewAuthMode),
		tree: claude.env.Agents.Tree, hostProof: hostProof,
	}
	if claude.cordon != nil {
		review.clis = cordonedReviewCLIs{
			codex: claude.cordon.Backend.HasCodexCLI(), antigravity: claude.cordon.Backend.HasAntigravityCLI(),
		}
	}
	return review
}

func (r requiredReview) check(ctx context.Context, st *store.Store, now time.Time) MonitoredReview {
	err := r.admissible(ctx, st, now)
	switch {
	case err == nil:
		return MonitoredReviewAvailable
	case indeterminate(ctx, st, err):
		return MonitoredReviewUnknown
	}
	return MonitoredReviewBlocked
}

func (r requiredReview) admissible(ctx context.Context, st *store.Store, now time.Time) error {
	if err := reviewerHasCordonedLaunch(r.provider, r.clis); err != nil {
		return err
	}
	if err := r.hostProof(ctx); err != nil {
		return err
	}
	return checkRoutedAgents(ctx, st, r.tree, domain.RoleReviewer, func(tree agenttree.Tree) error {
		agent, err := CheckReviewRoleAgent(
			ctx, st, tree, ReviewRole(domain.RoleReviewer, r.provider, r.egress), now)
		if err != nil {
			return err
		}
		if err := r.signedIn(ctx, st, agent.RoleAgent); err != nil {
			return err
		}
		return engine.CheckCordonedReviewCoverage(ctx, st, agent)
	})
}

func (r requiredReview) signedIn(ctx context.Context, st *store.Store, agent engine.RoleAgent) error {
	if agent.Enrollment.HarnessClient == domain.HarnessClientCodexCLI {
		if r.authMode != runnerio.CodexAuthSubscription {
			return fmt.Errorf("a cordoned Codex review runs only on a subscription, not %q", r.authMode)
		}
		if agent.Identity.ID != r.identity {
			return errors.New("the served Codex review source holds another identity's credential")
		}
		return codexSignedIn(ctx, st, agent.Identity.ID)
	}
	if !agent.Enrollment.AuthMethod.SignsInPerHost() {
		return nil
	}
	signIn := antigravitySignIn{
		enrollment: agent.Enrollment.ID, identity: agent.Identity.ID,
		host: domain.DaemonHostID, generation: agent.Generation.Ordinal,
	}
	return st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := signIn.approvedHome(ctx, tx, domain.AntigravityCallReview)
		return err
	})
}

func indeterminate(ctx context.Context, st *store.Store, refusal error) bool {
	var driverErr *sqlite.Error
	if ctx.Err() != nil || errors.As(refusal, &driverErr) || errors.Is(refusal, errAdmissionDependsOnRoute) ||
		errors.Is(refusal, context.Canceled) || errors.Is(refusal, context.DeadlineExceeded) {
		return true
	}
	_, unreadable := readExecutionHolds(ctx, st)
	return unreadable != nil
}

func (b *StartupBindings) checkDaemonHostProof(ctx context.Context) error {
	workflow := b.workflow.Load()
	if workflow == nil {
		return errors.New("no workflow is bound")
	}
	return workflow.CheckCordonedClass(ctx)
}
