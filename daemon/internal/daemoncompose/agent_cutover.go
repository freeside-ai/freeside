package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	AgentSelectionItemPrefix = "system-health-agent-selection-"
	RoleCausePrefix          = "role-"
	retiredCausePrefix       = "retired-"
)

var ErrRetiredIdentityOwnsWork = errors.New("a retired auth identity still owns open work")

type RoleAdmissionError struct {
	Role domain.RoleName
	Err  error
}

func (e *RoleAdmissionError) Error() string {
	return fmt.Sprintf("agent selection: role %s: %v", e.Role, e.Err)
}

func (e *RoleAdmissionError) Unwrap() error { return e.Err }

func ReviewRole(role domain.RoleName, provider reviewjournal.RoutedReviewProvider, egress []string) engine.ReviewRole {
	name, digest := reviewjournal.ProductionReviewPromptIdentity()
	return engine.ReviewRole{
		Role: role, PromptName: name, PromptDigest: digest,
		HarnessClient: provider.HarnessClient, Vendor: provider.Vendor,
		EffectiveEgress: egress, ValidModel: ValidReviewLaunchModel,
	}
}

func ShadowReviewProvider() reviewjournal.RoutedReviewProvider {
	provider, _ := reviewjournal.LookupRoutedReviewProvider(domain.HarnessClientClaudeCode)
	return provider
}

func ReviewProviderFor(
	ctx context.Context, st *store.Store, tree agenttree.Tree, role domain.RoleName,
) (reviewjournal.RoutedReviewProvider, error) {
	if role == domain.RoleShadowReviewer {
		return ShadowReviewProvider(), nil
	}
	harness, err := engine.RoleHarnessClient(ctx, st, tree, role)
	if err != nil {
		return reviewjournal.RoutedReviewProvider{}, &RoleAdmissionError{Role: role, Err: err}
	}
	provider, ok := reviewjournal.LookupRoutedReviewProvider(harness)
	if !ok {
		return reviewjournal.RoutedReviewProvider{}, &RoleAdmissionError{Role: role, Err: &ReviewProviderMismatch{
			Harness: harness,
		}}
	}
	return provider, nil
}

type ReviewProviderMismatch struct {
	Harness  domain.HarnessClientKind
	AuthMode runnerio.CodexAuthMode
}

func (e *ReviewProviderMismatch) Error() string {
	if e.AuthMode == "" {
		return fmt.Sprintf("the reviewer line's agent runs harness client %s, which has no routed review provider", e.Harness)
	}
	return fmt.Sprintf("-review-auth-mode %s is not a mode the %s reviewer accepts", e.AuthMode, e.Harness)
}

func (e *ReviewProviderMismatch) Unwrap() error { return engine.ErrAgentNotAdmissible }

func ReviewRoleAgent(
	ctx context.Context, st *store.Store, tree agenttree.Tree, role domain.RoleName, now time.Time,
) (engine.ReviewRoleAgent, error) {
	provider, err := ReviewProviderFor(ctx, st, tree, role)
	if err != nil {
		return engine.ReviewRoleAgent{}, err
	}
	return CheckReviewRoleAgent(ctx, st, tree, ReviewRole(role, provider, nil), now)
}

func CheckReviewRoleAgent(
	ctx context.Context, st *store.Store, tree agenttree.Tree, spec engine.ReviewRole, now time.Time,
) (engine.ReviewRoleAgent, error) {
	agent, err := engine.CheckReviewRole(ctx, st, tree, agentbaseline.RoleLaunch, spec, "", now)
	if err != nil {
		return agent, &RoleAdmissionError{Role: spec.Role, Err: err}
	}
	return agent, nil
}

func ResolveReviewSelection(
	ctx context.Context, st *store.Store, tree agenttree.Tree, cfg ClaudeDriverConfig, now time.Time,
) (ClaudeDriverConfig, error) {
	if cfg.OperatingMode != domain.ModeUnattended {
		return cfg, nil
	}
	provider, err := ReviewProviderFor(ctx, st, tree, domain.RoleReviewer)
	if err != nil {
		return cfg, err
	}
	if err := RequireReviewAuthMode(provider, cfg.ReviewAuthMode); err != nil {
		return cfg, err
	}
	reviewer, err := composableReviewAgent(
		CheckReviewRoleAgent(ctx, st, tree, ReviewRole(domain.RoleReviewer, provider, nil), now))
	if err != nil {
		return cfg, err
	}
	cfg.ReviewProvider = provider
	cfg.ReviewAuthIdentityID, cfg.ReviewCostOwner = reviewer.Identity.ID, reviewer.Identity.CostOwner
	cfg.ReviewModel, cfg.ReviewReasoningEffort = reviewer.Model, reviewer.NativeEffort
	if cfg.ShadowReviewImage == "" {
		return cfg, nil
	}
	shadow, err := composableReviewAgent(ReviewRoleAgent(ctx, st, tree, domain.RoleShadowReviewer, now))
	if err != nil {
		return cfg, err
	}
	cfg.ShadowReviewAuthIdentityID, cfg.ShadowReviewCostOwner = shadow.Identity.ID, shadow.Identity.CostOwner
	cfg.ShadowReviewModel, cfg.ShadowReviewReasoningEffort = shadow.Model, shadow.NativeEffort
	return cfg, nil
}

func composableReviewAgent(agent engine.ReviewRoleAgent, err error) (engine.ReviewRoleAgent, error) {
	if errors.Is(err, domain.ErrGenerationIntegrityMarked) {
		return agent, nil
	}
	return agent, err
}

func RequireReviewAuthMode(provider reviewjournal.RoutedReviewProvider, mode runnerio.CodexAuthMode) error {
	if !provider.AcceptsAuthMode(mode) {
		return &RoleAdmissionError{Role: domain.RoleReviewer, Err: &ReviewProviderMismatch{
			Harness: provider.HarnessClient, AuthMode: mode,
		}}
	}
	return nil
}

func RoutedReviewEndpoints(provider reviewjournal.RoutedReviewProvider, mode runnerio.CodexAuthMode) []string {
	switch provider.Vendor {
	case domain.AgentVendorClaude:
		return []string{"api.anthropic.com:443"}
	case domain.AgentVendorCodex:
		if mode == runnerio.CodexAuthAPIKey {
			return []string{"api.openai.com:443"}
		}
		return []string{"chatgpt.com:443"}
	case domain.AgentVendorAntigravity:
		return []string{
			"daily-cloudcode-pa.googleapis.com:443", "oauth2.googleapis.com:443", "www.googleapis.com:443",
		}
	}
	return nil
}

func RoutedReviewConfig(provider reviewjournal.RoutedReviewProvider, cfg ward.CodexReviewConfig) ward.CodexReviewConfig {
	switch provider.Vendor {
	case domain.AgentVendorCodex:
		cfg.AccessTokenLifetimeFloor, cfg.AccessTokenRefreshThreshold = time.Hour, 2*time.Hour
	case domain.AgentVendorClaude:
	case domain.AgentVendorAntigravity:
	}
	return cfg
}

func ReviewAdmission(
	st *store.Store, tree agenttree.Tree, spec engine.ReviewRole, now func() time.Time,
) func(context.Context, exec.ReviewRequest) error {
	role := spec.Role
	return func(ctx context.Context, req exec.ReviewRequest) error {
		agent, err := engine.CheckReviewRole(
			ctx, st, tree, agentbaseline.RoleLaunch, spec, req.RunID, now())
		if err != nil {
			return &RoleAdmissionError{Role: role, Err: err}
		}
		admitted := req.Admission
		if admitted.Role != role || admitted.AuthIdentityID != agent.Identity.ID ||
			admitted.AgentBinding.RouteModelID != agent.Model ||
			admitted.AgentBinding.NativeEffort != agent.NativeEffort {
			chose := agent.Describe()
			if agent.TaskLine != nil {
				chose = fmt.Sprintf("%s (task line %s)", chose, agent.TaskLine.ID)
			}
			return &RoleAdmissionError{Role: role, Err: fmt.Errorf(
				"the invocation was admitted as %s under identity %s, the line now selects %s for %s under %s: %w",
				admitted.Role, admitted.AuthIdentityID, chose, role, agent.Identity.ID, engine.ErrAgentNotAdmissible)}
		}
		if admitted.Cordoned() {
			if err := engine.CheckCordonedReviewCoverage(ctx, st, agent); err != nil {
				return &RoleAdmissionError{Role: role, Err: err}
			}
		}
		return nil
	}
}

func refuseWardReviewLaunch(context.Context, exec.ReviewRequest) error {
	return fmt.Errorf("a review outside the cordon: %w", domain.ErrWardRetired)
}

func reviewCredential(
	provider reviewjournal.RoutedReviewProvider,
	read func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error),
) func(context.Context, domain.ReviewAdmission) (ward.ReviewCredential, error) {
	return func(ctx context.Context, admission domain.ReviewAdmission) (ward.ReviewCredential, error) {
		binding := admission.AgentBinding
		if provider.Vendor != domain.AgentVendorClaude {
			return ward.ReviewCredential{}, fmt.Errorf(
				"a %s review source reads no credential of another identity: %w",
				provider.HarnessClient, engine.ErrAgentNotAdmissible)
		}
		token, err := read(ctx, binding.EnrollmentID, binding.EnrollmentGeneration)
		if err != nil {
			err = fmt.Errorf("enrollment %s generation %d: %w", binding.EnrollmentID, binding.EnrollmentGeneration, err)
			if errors.Is(err, credential.ErrCredentialReadUnsupported) ||
				errors.Is(err, credential.ErrCredentialReadGenerationChanged) ||
				errors.Is(err, credential.ErrCredentialReadDigestMismatch) {
				return ward.ReviewCredential{}, errors.Join(engine.ErrAgentNotAdmissible, err)
			}
			return ward.ReviewCredential{}, &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
		}
		body := token.Reveal()
		defer clear(body)
		return ward.NewReviewCredential(body), nil
	}
}

func ReviewAdmitter(
	st *store.Store, agents engine.AgentSelection, roles map[domain.RoleName]engine.ReviewRole,
) engine.ReviewAdmitter {
	return func(
		ctx context.Context, role domain.RoleName, runID domain.RunID,
		invocationID domain.InvocationID, class domain.RunnerBackendClass, admittedAt time.Time,
	) (domain.ReviewAdmission, error) {
		spec, ok := roles[role]
		if !ok {
			return domain.ReviewAdmission{}, &RoleAdmissionError{Role: role, Err: fmt.Errorf(
				"no review source is composed for the role: %w", engine.ErrAgentNotAdmissible)}
		}
		admission, err := agents.AdmitReview(
			ctx, st, spec, runID, invocationID, class, admittedAt)
		if err != nil {
			return domain.ReviewAdmission{}, &RoleAdmissionError{Role: role, Err: err}
		}
		return admission, nil
	}
}

func CheckWriterRoles(
	ctx context.Context, st *store.Store, agents engine.AgentSelection,
	prompts map[domain.RoleName]domain.Digest, now time.Time,
) *RoleAdmissionError {
	return CheckWriterRolesOn(ctx, st, agents, domain.BackendFreshVMReadOnlyVolumeHandoff, prompts, now)
}

func CheckWriterRolesOn(
	ctx context.Context, st *store.Store, agents engine.AgentSelection, class domain.RunnerBackendClass,
	prompts map[domain.RoleName]domain.Digest, now time.Time,
) *RoleAdmissionError {
	return checkWriterRolesOn(ctx, st, agents, class, prompts, now)
}

func checkWriterRolesOn(
	ctx context.Context, st *store.Store, agents engine.AgentSelection, class domain.RunnerBackendClass,
	prompts map[domain.RoleName]domain.Digest, now time.Time,
) *RoleAdmissionError {
	for _, role := range []domain.RoleName{domain.RoleSpecifier, domain.RoleImplementer, domain.RoleRemediator} {
		_, err := agents.CheckRole(ctx, st, role, class, prompts[role], now)
		if err != nil && !errors.Is(err, domain.ErrGenerationIntegrityMarked) {
			return &RoleAdmissionError{Role: role, Err: err}
		}
	}
	return nil
}

type retiredWork struct {
	Identity domain.AuthIdentityID
	Tasks    []domain.Task
}

func retiredOpenWork(ctx context.Context, tx *store.ReadTx) ([]retiredWork, error) {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return nil, err
	}
	var retired []domain.AuthIdentityID
	for _, identity := range identities {
		if identity.Enabled {
			continue
		}
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return nil, err
		}
		if len(enrollments) == 0 {
			retired = append(retired, identity.ID)
		}
	}
	if len(retired) == 0 {
		return nil, nil
	}
	owned, err := LegacyOpenTasks(ctx, tx)
	if err != nil {
		return nil, err
	}
	var work []retiredWork
	for _, identity := range retired {
		if tasks := owned[identity]; len(tasks) != 0 {
			work = append(work, retiredWork{Identity: identity, Tasks: tasks})
		}
	}
	return work, nil
}

func AgentSelectionGate(st *store.Store, failure *RoleAdmissionError) func(context.Context) error {
	return newAgentSelectionGate(st, failure).admit
}

type agentSelectionGate struct {
	st      *store.Store
	failure atomic.Pointer[RoleAdmissionError]
	check   func(context.Context) *RoleAdmissionError
}

func newAgentSelectionGate(st *store.Store, failure *RoleAdmissionError) *agentSelectionGate {
	gate := &agentSelectionGate{st: st}
	gate.failure.Store(failure)
	return gate
}

func (g *agentSelectionGate) admit(ctx context.Context) error {
	if failure := g.failure.Load(); failure != nil {
		return failure
	}
	var work []retiredWork
	if err := g.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		work, err = retiredOpenWork(ctx, tx)
		return err
	}); err != nil {
		return fmt.Errorf("read retired identities: %w", err)
	}
	if len(work) != 0 {
		return fmt.Errorf("auth identity %s, task %s: %w",
			work[0].Identity, work[0].Tasks[0].ID, ErrRetiredIdentityOwnsWork)
	}
	return nil
}

func (g *agentSelectionGate) current() *RoleAdmissionError {
	return g.failure.Load()
}

func (g *agentSelectionGate) holdUncovered(ctx context.Context) *RoleAdmissionError {
	if g.check == nil || g.current() != nil {
		return g.current()
	}
	if failure := g.check(ctx); failure != nil && launchCoverageRefusal(failure) {
		g.failure.CompareAndSwap(nil, failure)
	}
	return g.current()
}

func (g *agentSelectionGate) recheck(
	ctx context.Context, check func(context.Context) *RoleAdmissionError, now time.Time,
) error {
	failure := g.failure.Load()
	if failure == nil || !launchCoverageRefusal(failure) {
		return nil
	}
	if check(ctx) != nil {
		return nil
	}
	if err := convergeHealthItems(ctx, g.st, agentSelectionItemKind, nil, func(cause string) bool {
		return strings.HasPrefix(cause, retiredCausePrefix)
	}, now); err != nil {
		return fmt.Errorf("resolve the writer-role items: %w", err)
	}
	g.failure.CompareAndSwap(failure, nil)
	return nil
}

func launchCoverageRefusal(err error) bool {
	var refusal *engine.AgentAdmissionRefusal
	return errors.As(err, &refusal) && refusal.Refusal.Check == domain.AdmissionCheckAgentLaunchCoverage
}

func startupNow(now func() time.Time) time.Time {
	if now != nil {
		return now().UTC()
	}
	return time.Now().UTC()
}

func ActivateAgentSelection(
	ctx context.Context, st *store.Store, failure *RoleAdmissionError, now time.Time,
) error {
	var (
		work   []retiredWork
		update string
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if work, err = retiredOpenWork(ctx, tx); err != nil {
			return err
		}
		if failure != nil && launchCoverageRefusal(failure) {
			unserved, found, err := unservedCordonUpdate(ctx, tx)
			if found {
				update = unserved.sentence()
			}
			return err
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read retired identities: %w", err)
	}
	causes := map[string]string{}
	if failure != nil {
		causes[RoleCausePrefix+string(failure.Role)] = fmt.Sprintf(
			"Agent selection is not active: role %s cannot be admitted (%v). The daemon admits no work "+
				"until the agent tree and the store agree; fix the line or the enrollment and restart. "+
				roleItemCloses, failure.Role, failure.Err) + update
	}
	for _, retired := range work {
		ids := make([]string, 0, len(retired.Tasks))
		for _, task := range retired.Tasks {
			ids = append(ids, string(task.ID))
		}
		causes[retiredCausePrefix+contentaddr.Sum([]byte(retired.Identity))] = fmt.Sprintf(
			"Auth identity %s is disabled, holds no enrollment, and still owns open work: %s. "+
				"The daemon admits no work through the lineup while it does. Stop the daemon and either "+
				"adopt the identity with auth adopt, or retire it with auth adopt -retire-unadoptable %s, "+
				"which stops these tasks. The daemon confirms the cancellations after its next start; "+
				"restart it once more after that to clear this item.",
			retired.Identity, strings.Join(ids, ", "), retired.Identity)
	}
	return convergeHealthItems(ctx, st, agentSelectionItemKind, agentSelectionCauses(causes), nil, now)
}

const roleItemCloses = "This item closes on the next start whose writer-role check passes; that start reruns " +
	"the adapter conformance proof, so a proof that load killed needs only the start. A failed adapter " +
	"conformance check also closes, without a start, once a later adapter proof passes, including the " +
	"daemon's retry of a proof that ran out its budget."

func IsWriterRoleItem(id domain.ItemID) bool {
	return strings.HasPrefix(string(id), AgentSelectionItemPrefix+RoleCausePrefix)
}

func ReportRoleFailure(ctx context.Context, st *store.Store, failure *RoleAdmissionError, now time.Time) error {
	return convergeHealthItems(ctx, st, agentSelectionItemKind, agentSelectionCauses(map[string]string{
		RoleCausePrefix + string(failure.Role): fmt.Sprintf(
			"Agent selection is not active: role %s cannot be admitted (%v). The daemon did not start; "+
				"fix the line or the enrollment and restart. "+roleItemCloses, failure.Role, failure.Err),
	}), func(cause string) bool { return strings.HasPrefix(cause, retiredCausePrefix) }, now)
}

type healthItemKind struct {
	Prefix string
	Code   string
}

type healthCause struct {
	Reason  string
	Posture domain.HealthPosture
	Impairs domain.ImpairedCapability
}

var agentSelectionItemKind = healthItemKind{Prefix: AgentSelectionItemPrefix, Code: "agent_selection_inactive"}

func agentSelectionCauses(reasons map[string]string) map[string]healthCause {
	causes := make(map[string]healthCause, len(reasons))
	for cause, reason := range reasons {
		causes[cause] = healthCause{
			Reason: reason, Posture: domain.HealthPostureBlocking,
			Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		}
	}
	return causes
}

func convergeHealthItems(
	ctx context.Context, st *store.Store, kind healthItemKind, causes map[string]healthCause,
	keep func(cause string) bool, now time.Time,
) error {
	return st.Write(ctx, func(tx *store.WriteTx) error {
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		open := map[string]bool{}
		for _, item := range items {
			rest, ok := strings.CutPrefix(string(item.ID), kind.Prefix)
			if !ok {
				continue
			}
			cause := rest[:max(strings.LastIndexByte(rest, '-'), 0)]
			if _, current := causes[cause]; current {
				open[cause] = true
				continue
			}
			if keep != nil && keep(cause) {
				continue
			}
			item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, now.UTC(),
				"Resolved when the condition this item reported cleared.", nil)
			if err != nil {
				return err
			}
			item.ItemVersion++
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
		names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(causes))
		for cause := range causes {
			keys = append(keys, cause)
		}
		slices.Sort(keys)
		createdAt := now.UTC()
		for _, cause := range keys {
			if open[cause] {
				continue
			}
			posture := causes[cause].Posture
			item, err := domain.NewAttentionItem(domain.AttentionItemInput{
				ID:        domain.ItemID(fmt.Sprintf("%s%s-%d", kind.Prefix, cause, state.Revision+1)),
				ProjectID: "project-system", Subject: subject,
				Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
				Reason:            causes[cause].Reason,
				RequestedDecision: []domain.Action{domain.ActionAcknowledge},
				HealthDiagnostic:  &domain.HealthDiagnostic{Code: kind.Code, Impairs: causes[cause].Impairs},
				DisplayNames:      names, ItemVersion: 1,
				InterruptionClass: domain.InterruptionExceptional,
				CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
			}, nil)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		return nil
	})
}
