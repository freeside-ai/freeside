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
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

// Agent selection replaced the identity flags (plan §5.4, issue #867). The
// daemon reads every identity it runs under from the lineup, and before it
// admits anything it checks that each role its configuration asks work from
// resolves and that no retired identity still owns open work. The daemon
// never retires an identity or stops a task on what it finds: it holds
// admission and says why. Retiring is the operator's act, through auth adopt.

const (
	AgentSelectionItemPrefix = "system-health-agent-selection-"
	RoleCausePrefix          = "role-"
	retiredCausePrefix       = "retired-"
)

// ErrRetiredIdentityOwnsWork holds lineup admission while a retired
// identity still owns an open task.
var ErrRetiredIdentityOwnsWork = errors.New("a retired auth identity still owns open work")

// RoleAdmissionError names the role whose lineup line the daemon cannot run.
type RoleAdmissionError struct {
	Role domain.RoleName
	Err  error
}

func (e *RoleAdmissionError) Error() string {
	return fmt.Sprintf("agent selection: role %s: %v", e.Role, e.Err)
}

func (e *RoleAdmissionError) Unwrap() error { return e.Err }

// ReviewRole is what this daemon's composition fixes about a review role's
// source: the code-owned review prompt, the harness client the source drives
// and its vendor (provider), the model shape the review launch can pass, and
// the allowlist the source's proxy admits.
func ReviewRole(role domain.RoleName, provider ward.RoutedReviewProvider, egress []string) engine.ReviewRole {
	name, digest := ward.ProductionReviewPromptIdentity()
	return engine.ReviewRole{
		Role: role, PromptName: name, PromptDigest: digest,
		HarnessClient: provider.HarnessClient, Vendor: provider.Vendor,
		EffectiveEgress: egress, ValidModel: ValidReviewLaunchModel,
	}
}

// ShadowReviewProvider is the shadow reviewer's provider. The shadow arm is
// Claude only (domain.ShadowReviewSource has the one member claude_local), so
// its line is held to Claude whatever the routed reviewer runs.
func ShadowReviewProvider() ward.RoutedReviewProvider {
	provider, _ := ward.LookupRoutedReviewProvider(domain.HarnessClientClaudeCode)
	return provider
}

// ReviewProviderFor selects the provider the daemon composes for a review
// role. The reviewer line selects it (#397): the harness its agent runs picks
// the routed source, and a harness ward keeps no routed provider for is
// refused rather than run on an unproven source. There is no flag or setting
// beside the line, so a restart with the same lineup composes the same source.
// A marked generation does not stop the selection: the review check that
// follows reports it.
func ReviewProviderFor(
	ctx context.Context, st *store.Store, tree agenttree.Tree, role domain.RoleName,
) (ward.RoutedReviewProvider, error) {
	if role == domain.RoleShadowReviewer {
		return ShadowReviewProvider(), nil
	}
	harness, err := engine.RoleHarnessClient(ctx, st, tree, role)
	if err != nil {
		return ward.RoutedReviewProvider{}, &RoleAdmissionError{Role: role, Err: err}
	}
	provider, ok := ward.LookupRoutedReviewProvider(harness)
	if !ok {
		return ward.RoutedReviewProvider{}, &RoleAdmissionError{Role: role, Err: &ReviewProviderMismatch{
			Harness: harness,
		}}
	}
	return provider, nil
}

// ReviewProviderMismatch is a reviewer line the daemon cannot compose a
// routed review for under this configuration: its harness has no routed
// provider, or AuthMode is a -review-auth-mode that provider does not deliver.
// Its text names only the harness and the mode, never the operator-authored
// agent name, so preflight can show it as evidence.
type ReviewProviderMismatch struct {
	Harness  domain.HarnessClientKind
	AuthMode ward.CodexAuthMode
}

func (e *ReviewProviderMismatch) Error() string {
	if e.AuthMode == "" {
		return fmt.Sprintf("the reviewer line's agent runs harness client %s, which has no routed review provider", e.Harness)
	}
	return fmt.Sprintf("-review-auth-mode %s is not a mode the %s reviewer accepts", e.AuthMode, e.Harness)
}

func (e *ReviewProviderMismatch) Unwrap() error { return engine.ErrAgentNotAdmissible }

// ReviewRoleAgent resolves a review role's line and runs the review admission
// checks (engine.CheckReviewRole) with no task in view: the startup and
// preflight checks, and the values the review sources are composed with.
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

// ResolveReviewSelection fills the routed review provider, and the review
// identities, cost owners, models, and efforts the removed flags carried, from
// the reviewer and shadow reviewer lines, so the review sources and the
// approved configuration digests read the values the lineup selects. A role
// the configuration does not use is not resolved. The routed review auth mode
// stays a flag, and it must be one the selected provider delivers. A role
// whose only failure is a marked generation is composed anyway
// (composableReviewAgent).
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

// composableReviewAgent accepts a review role whose only failure is a marked
// generation, with the agent the check returned alongside its refusal. A mark
// holds only the admissions that would run on that generation (the owner decision
// on #1740): the source is composed from the line, and its admission refuses
// each launch until the enrollment is re-enrolled. Any other failure still
// stops startup.
func composableReviewAgent(agent engine.ReviewRoleAgent, err error) (engine.ReviewRoleAgent, error) {
	if errors.Is(err, domain.ErrGenerationIntegrityMarked) {
		return agent, nil
	}
	return agent, err
}

// RequireReviewAuthMode refuses a -review-auth-mode the routed provider does
// not deliver: a setup token for Codex, or a subscription or API key for
// Claude. The flag is not derived from the line, because Codex has two modes;
// one agree-or-refuse rule covers both harnesses.
func RequireReviewAuthMode(provider ward.RoutedReviewProvider, mode ward.CodexAuthMode) error {
	if !provider.AcceptsAuthMode(mode) {
		return &RoleAdmissionError{Role: domain.RoleReviewer, Err: &ReviewProviderMismatch{
			Harness: provider.HarnessClient, AuthMode: mode,
		}}
	}
	return nil
}

// RoutedReviewEndpoints is the allowlist the routed review proxy admits: the
// Anthropic API for Claude, and for Codex the ChatGPT backend under a
// subscription or the OpenAI API under an API key.
func RoutedReviewEndpoints(provider ward.RoutedReviewProvider, mode ward.CodexAuthMode) []string {
	switch provider.Vendor {
	case domain.AgentVendorClaude:
		return []string{"api.anthropic.com:443"}
	case domain.AgentVendorCodex:
		if mode == ward.CodexAuthAPIKey {
			return []string{"api.openai.com:443"}
		}
		return []string{"chatgpt.com:443"}
	case domain.AgentVendorAntigravity:
		return ward.AntigravityReviewEndpoints()
	}
	return nil
}

// RoutedReviewConfig adds the provider's credential floors to a routed review
// configuration: Codex's OAuth access token must outlive the review, while a
// Claude setup token carries no lifetime and takes none (the shadow source's
// shape).
func RoutedReviewConfig(provider ward.RoutedReviewProvider, cfg ward.CodexReviewConfig) ward.CodexReviewConfig {
	switch provider.Vendor {
	case domain.AgentVendorCodex:
		cfg.AccessTokenLifetimeFloor, cfg.AccessTokenRefreshThreshold = time.Hour, 2*time.Hour
	case domain.AgentVendorClaude:
	case domain.AgentVendorAntigravity:
	}
	return cfg
}

// ReviewAdmission is the check a review source runs before each launch: the
// role's line, the task's reviewer line or else the lineup's, still resolves,
// still holds a current credential, and still selects the agent the request's
// snapshot names (engine.CheckReviewRole). The tree is fixed for the daemon's
// run, so what can change is the store (a disabled identity, a credential that
// expired, a task line) and the clock (a credential window that closed).
//
// The engine admitted the request's invocation once, before it asked the
// source, and the request carries that snapshot. This check is not that
// admission and never replaces the snapshot: it is the recheck at the instant
// a launch starts, which may be a restart and a lineup later. The source
// launches the identity, model, and effort the snapshot names, so a snapshot
// naming another of the three than the line resolves now is refused: the
// launch would run one agent and the line would select another. spec is the
// role the source was composed for, so a line that moved to another harness
// or vendor is refused as well. Whether the source can deliver the selected
// identity's credential is the source's own check.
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
			// The refusal is a review failure's recorded reason, so it prints
			// neither model: either can be an operator's line, and a
			// credential can be pasted into one. It names the line instead.
			chose := agent.Describe()
			if agent.TaskLine != nil {
				chose = fmt.Sprintf("%s (task line %s)", chose, agent.TaskLine.ID)
			}
			return &RoleAdmissionError{Role: role, Err: fmt.Errorf(
				"the invocation was admitted as %s under identity %s, the line now selects %s for %s under %s: %w",
				admitted.Role, admitted.AuthIdentityID, chose, role, agent.Identity.ID, engine.ErrAgentNotAdmissible)}
		}
		return nil
	}
}

// reviewCredential reads the credential of an identity other than the one
// the routed review source was composed with, for a request whose task's
// reviewer line selected an agent under it (#1981): the token of the
// enrollment generation the request's snapshot admitted, read under the
// identity's read hold and held to that generation's digest (read is
// wardstore.CredentialReader.Read). The composed identity keeps its host
// snapshot. A Codex credential is a host snapshot under the composed
// identity's refresh lease, so a Codex source refuses every other identity.
func reviewCredential(
	provider ward.RoutedReviewProvider,
	read func(context.Context, domain.ClientEnrollmentID, int) (ward.SetupToken, error),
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
			// A store that is not the admitted one fails the review as the
			// snapshot does: no retry makes it the admitted one. A store that
			// is changing or a read that did not finish is retried.
			if errors.Is(err, wardstore.ErrCredentialReadUnsupported) ||
				errors.Is(err, wardstore.ErrCredentialReadGenerationChanged) ||
				errors.Is(err, wardstore.ErrCredentialReadDigestMismatch) {
				return ward.ReviewCredential{}, errors.Join(engine.ErrAgentNotAdmissible, err)
			}
			return ward.ReviewCredential{}, &exec.ReviewSourceFailure{Class: domain.ReviewFailureTransient, Err: err}
		}
		body := token.Reveal()
		defer clear(body)
		return ward.NewReviewCredential(body), nil
	}
}

// ReviewAdmitter admits a review invocation through the lineup the daemon
// loaded (engine.AgentSelection.AdmitReview), against the role the daemon
// composed a source for. Each role's snapshot records the allowlist that
// role's review proxy admits, which is the source's own and not the writer
// stages' egress the selection carries.
func ReviewAdmitter(
	st *store.Store, agents engine.AgentSelection, roles map[domain.RoleName]engine.ReviewRole,
) engine.ReviewAdmitter {
	return func(
		ctx context.Context, role domain.RoleName, runID domain.RunID,
		invocationID domain.InvocationID, admittedAt time.Time,
	) (domain.ReviewAdmission, error) {
		spec, ok := roles[role]
		if !ok {
			return domain.ReviewAdmission{}, &RoleAdmissionError{Role: role, Err: fmt.Errorf(
				"no review source is composed for the role: %w", engine.ErrAgentNotAdmissible)}
		}
		admission, err := agents.AdmitReview(
			ctx, st, spec, runID, invocationID, admittedAt)
		if err != nil {
			return domain.ReviewAdmission{}, &RoleAdmissionError{Role: role, Err: err}
		}
		return admission, nil
	}
}

// CheckWriterRoles runs the five admission steps for each writer role with
// the prompt the daemon runs it on, and returns the first role that fails.
//
// A role whose generation is marked is skipped, not returned. A mark holds
// only the admissions that would run on that generation (the owner decision
// on #1740), and each attempt's own admission refuses those until the
// enrollment is re-enrolled; returning it here would hold the whole lineup
// for the daemon's run. The mark refuses at resolution, so that role's later
// steps go unchecked until an attempt runs them.
func CheckWriterRoles(
	ctx context.Context, st *store.Store, agents engine.AgentSelection,
	prompts map[domain.RoleName]domain.Digest, now time.Time,
) *RoleAdmissionError {
	for _, role := range []domain.RoleName{domain.RoleSpecifier, domain.RoleImplementer, domain.RoleRemediator} {
		_, err := agents.CheckRole(ctx, st, role, prompts[role], now)
		if err != nil && !errors.Is(err, domain.ErrGenerationIntegrityMarked) {
			return &RoleAdmissionError{Role: role, Err: err}
		}
	}
	return nil
}

// retiredWork is one retired identity and the open tasks it still owns.
type retiredWork struct {
	Identity domain.AuthIdentityID
	Tasks    []domain.Task
}

// retiredOpenWork finds the open tasks of retired identities. An identity is
// retired when it is disabled and holds no enrollment: no agent can resolve
// to it, so work admitted under it cannot continue through the lineup. That
// state is also what a flag-era identity nobody adopted yet looks like when
// it was stored disabled, which is why the daemon only reports it.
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

// AgentSelectionGate holds every lineup admission while selection is not
// active: a writer role failed its startup check, or a retired identity still
// owns open work. The role check is fixed for the daemon's run, except that
// a launch-coverage failure lifts once a later adapter proof passes
// (agentSelectionGate.recheck); this function's gate is never rechecked. A
// marked generation is not a failure of the role check (CheckWriterRoles),
// so it holds nothing here and re-enrollment needs no restart. The retired
// work is read again on each admission, so the gate opens once that work is
// closed; the item activation raised stays open until the next start.
func AgentSelectionGate(st *store.Store, failure *RoleAdmissionError) func(context.Context) error {
	return newAgentSelectionGate(st, failure).admit
}

// agentSelectionGate is AgentSelectionGate's gate, holding the start's
// writer-role failure where recheck can clear it.
type agentSelectionGate struct {
	st      *store.Store
	failure atomic.Pointer[RoleAdmissionError]
}

func newAgentSelectionGate(st *store.Store, failure *RoleAdmissionError) *agentSelectionGate {
	gate := &agentSelectionGate{st: st}
	gate.failure.Store(failure)
	return gate
}

// admit is the gate every lineup admission passes (engine.AgentSelection.Gate).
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

// current is the writer-role failure the gate holds now, nil once none does.
func (g *agentSelectionGate) current() *RoleAdmissionError {
	return g.failure.Load()
}

// recheck lifts a start-time writer-role failure that a later adapter proof
// can clear: a launch-coverage refusal (domain.AdmissionCheckAgentLaunchCoverage),
// which the start's proof leaves when it fails or runs out its budget. It
// re-checks by running check, the five admission steps for every writer
// role against current store state (CheckWriterRoles, the check a start
// runs), and lifts the failure only when check passes every role. It never
// trusts the new adapter record alone. Then it resolves the writer-role
// agent_selection_inactive items, leaving a retired identity's, and only
// once they are resolved opens the gate. A failure of any other kind, a
// check that still fails, or a store error keeps the gate closed.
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

// launchCoverageRefusal reports whether err is an admission refusal at the
// launch-coverage step.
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

// ActivateAgentSelection runs once at startup, before the engine loops, and
// converges the system_health items: one per failing role, one per retired
// identity that still owns open work. An item whose cause is gone is
// resolved. It cancels nothing.
func ActivateAgentSelection(
	ctx context.Context, st *store.Store, failure *RoleAdmissionError, now time.Time,
) error {
	var work []retiredWork
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		work, err = retiredOpenWork(ctx, tx)
		return err
	}); err != nil {
		return fmt.Errorf("read retired identities: %w", err)
	}
	causes := map[string]string{}
	if failure != nil {
		causes[RoleCausePrefix+string(failure.Role)] = fmt.Sprintf(
			"Agent selection is not active: role %s cannot be admitted (%v). The daemon admits no work "+
				"until the agent tree and the store agree; fix the line or the enrollment and restart. "+
				roleItemCloses, failure.Role, failure.Err)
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

// roleItemCloses tells the operator what clears a writer role's item. The
// start reruns the adapter conformance proof, so a proof that failed only
// because load killed it needs nothing but that start. A launch-coverage
// failure also closes without one, when a later adapter proof passes and
// the writer-role check passes with it (agentSelectionGate.recheck),
// including the daemon's own retry of a proof that ran out its budget.
const roleItemCloses = "This item closes on the next start whose writer-role check passes; that start reruns " +
	"the adapter conformance proof, so a proof that load killed needs only the start. A failed adapter " +
	"conformance check also closes, without a start, once a later adapter proof passes, including the " +
	"daemon's retry of a proof that ran out its budget."

// IsWriterRoleItem reports whether id names a writer role's agent-selection
// item, which the next start whose writer-role check passes closes. A
// retired identity's item is not one: it waits on the operator.
func IsWriterRoleItem(id domain.ItemID) bool {
	return strings.HasPrefix(string(id), AgentSelectionItemPrefix+RoleCausePrefix)
}

// ReportRoleFailure records the item for a role failure that stopped startup
// before the engine existed. The retirement items are left as they are: the
// next start that composes converges them.
func ReportRoleFailure(ctx context.Context, st *store.Store, failure *RoleAdmissionError, now time.Time) error {
	return convergeHealthItems(ctx, st, agentSelectionItemKind, agentSelectionCauses(map[string]string{
		RoleCausePrefix + string(failure.Role): fmt.Sprintf(
			"Agent selection is not active: role %s cannot be admitted (%v). The daemon did not start; "+
				"fix the line or the enrollment and restart. "+roleItemCloses, failure.Role, failure.Err),
	}), func(cause string) bool { return strings.HasPrefix(cause, retiredCausePrefix) }, now)
}

// healthItemKind is one family of system_health items the daemon converges
// by cause. An item's id is the prefix, the cause, and the revision that
// created it, so two kinds must not share a prefix.
type healthItemKind struct {
	Prefix string
	Code   string
}

// healthCause is one open condition of a kind: what the item says, and
// whether it holds unattended admission.
type healthCause struct {
	Reason  string
	Posture domain.HealthPosture
	Impairs domain.ImpairedCapability
}

var agentSelectionItemKind = healthItemKind{Prefix: AgentSelectionItemPrefix, Code: "agent_selection_inactive"}

// agentSelectionCauses gives every agent-selection cause its one posture: an
// inactive selection admits no work, so each item blocks.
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

// convergeHealthItems keeps one open system_health item of the kind per
// cause, keyed by the cause in the item id, and resolves the kind's items
// whose cause is gone. An item whose cause a non-nil keep reports true for is
// left alone, which is how a caller converges part of a kind. An item already
// open for a cause is not rewritten: its reason is the one it opened with.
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
			// The id ends with the revision that created it.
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
