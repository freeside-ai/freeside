package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var judgmentCallAudits = []domain.InterimCallLaunchAudit{{
	AdapterDigest: "sha256:3a7d6167dd93ef441a2533456f754b5b4dd643f0a81543f9c232de73f9fa4938",
	HarnessBuild:  "claude-code 2.1.267",
	AuditedOn:     "2026-09-09",
}, {
	AdapterDigest: "sha256:b6b0ddc8d05d55d198a72b7a15824c943b702cf7a50a855b040c2436bab55a5b",
	HarnessBuild:  "claude-code 2.1.267",
	AuditedOn:     "2026-10-11",
}}

func judgmentCallAuditFor(adapter domain.Digest) *domain.InterimCallLaunchAudit {
	for _, audit := range judgmentCallAudits {
		if audit.AdapterDigest == adapter {
			return &audit
		}
	}
	return nil
}

func JudgmentSites(budget inference.Budget) []inference.Site {
	return []inference.Site{
		inference.ClassifierSite(budget), inference.AdjudicatorSite(budget),
		inference.DuplicateSearchSite(budget), inference.FollowUpFilingAuthorSite(budget),
		inference.DriftAuditorSite(budget),
		inference.DiagnosticSite(budget), inference.DiscussionSite(budget),
		inference.TaskNamerSite(budget),
		inference.PublicationAuthorExplainSite(budget),
		inference.PublicationAuthorProposeSite(budget),
		inference.TriagerSite(budget),
		inference.IntegrationSite(budget),
		inference.CleanupSite(budget),
	}
}

func openAdvisoryStore(stateDir string, sites []inference.Site) (*advisory.Store, error) {
	return advisory.Open(filepath.Join(stateDir, "advisory.json"), 2_000, inference.MaxSiteOutputBytes(sites))
}

type JudgmentRuntime struct {
	Driver       inference.Driver
	AuthorPrompt []byte
}

type JudgmentRoles struct {
	Now         func() time.Time
	Store       *store.Store
	Tree        agenttree.Tree
	Revision    domain.Digest
	Runtime     JudgmentRuntime
	Credentials *JudgmentCredentials
}

func judgmentRolePrompt(role domain.RoleName, authorPrompt []byte) (inference.RolePrompt, bool) {
	if role == domain.RolePublicationAuthor {
		if len(authorPrompt) == 0 {
			return inference.RolePrompt{}, false
		}
		return inference.OperatorRolePrompt(role, authorPrompt), true
	}
	return inference.CodeOwnedRolePrompt(role)
}

func (j JudgmentRoles) ResolveRole(ctx context.Context, role domain.RoleName) (inference.RoleCall, error) {
	if j.Runtime.Driver == nil {
		return inference.RoleCall{}, inference.ErrRoleOff
	}
	prompt, ok := judgmentRolePrompt(role, j.Runtime.AuthorPrompt)
	if !ok || (role == domain.RoleTriager && !triagerAsked(j.Tree)) {
		return inference.RoleCall{}, inference.ErrRoleOff
	}
	var agent engine.RoleAgent
	var err error
	if role == domain.RoleAutomationAdvisor {
		lineup, lineupErr := j.Tree.ResolveLineup()
		if lineupErr != nil {
			return inference.RoleCall{}, lineupErr
		}
		if _, ok := lineup.Line(role); !ok {
			return inference.RoleCall{}, inference.ErrRoleOff
		}
		now := j.Now
		if now == nil {
			now = time.Now
		}
		err = j.Store.Read(ctx, func(tx *store.ReadTx) error {
			var routeErr error
			agent, routeErr = engine.AdvisorRoute(ctx, tx, j.Tree, now())
			return routeErr
		})
	} else {
		agent, err = engine.ResolveRole(ctx, j.Store, j.Tree, role)
	}
	if err != nil {
		return inference.RoleCall{}, err
	}
	adapter, err := judgmentCallAdapter(j.Tree, agent.Enrollment.HarnessClient, agent.Line.Names.Effort)
	if err != nil {
		return inference.RoleCall{}, fmt.Errorf("role %s: %w", role, err)
	}
	if agent, err = agent.Select(adapter); err != nil {
		return inference.RoleCall{}, fmt.Errorf("role %s: %w", role, err)
	}
	credential, err := j.Credentials.Token(ctx, agent.Enrollment.ID, agent.Generation.Ordinal)
	if err != nil {
		return inference.RoleCall{}, fmt.Errorf("role %s: %w", role, err)
	}
	var pool domain.UsagePool
	if err := j.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pool, err = tx.GetUsagePool(ctx, agent.Identity.EffectiveUsagePool())
		return err
	}); err != nil {
		return inference.RoleCall{}, fmt.Errorf("role %s: %w", role, err)
	}
	call := inference.RoleCall{
		Line: agent.Line, LineupRevision: j.Revision,
		Selection: agent.Selection, Route: agent.Route, Adapter: agent.Adapter,
		Enrollment: agent.Enrollment, Generation: agent.Generation, ExpiryMargin: AgentExpiryMargin,
		LaunchProof: judgmentCallAuditFor(agent.Adapter.Digest), Prompt: prompt,
		Driver: j.Runtime.Driver, Credential: credential,
		CredentialSource: inference.CredentialSourceEnrollment,
		UsagePool:        pool.ID, MaxCallsPerSite: pool.MaxCallsPerSite,
	}
	if role.JudgesWrittenWork() {
		if call.WriterLineage, err = WriterLineages(ctx, j.Store, j.Tree); err != nil {
			return inference.RoleCall{}, fmt.Errorf("role %s: %w", role, err)
		}
	}
	return call, nil
}

func judgmentCallAdapter(
	tree agenttree.Tree, client domain.HarnessClientKind, effort string,
) (domain.AdapterFragment, error) {
	var audited []domain.AdapterFragment
	for _, adapter := range tree.Adapters {
		if judgmentCallAuditFor(adapter.Fragment.Digest) != nil {
			audited = append(audited, adapter.Fragment)
		}
	}
	return domain.SelectAdapterForCall(audited, client, effort)
}

func triagerAsked(tree agenttree.Tree) bool {
	lineup, err := tree.ResolveLineup()
	if err != nil {
		return true
	}
	line, ok := lineup.Line(domain.RoleSpecifier)
	if !ok {
		return false
	}
	_, escalated := lineup.EscalatedCounterpart(domain.RoleSpecifier, line.Names.Enrollment)
	return escalated
}

func WriterLineages(ctx context.Context, st *store.Store, tree agenttree.Tree) (map[domain.RoleName]string, error) {
	lineages := make(map[domain.RoleName]string, len(domain.WritingRoles))
	for _, writer := range domain.WritingRoles {
		lineages[writer] = ""
	}
	lineup, err := tree.ResolveLineup()
	if err != nil {
		return lineages, nil
	}
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		for _, writer := range domain.WritingRoles {
			line, ok := lineup.Line(writer)
			if !ok {
				continue
			}
			enrollment, err := tx.GetClientEnrollment(ctx, domain.ClientEnrollmentID(line.Names.Enrollment))
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			lineages[writer] = domain.LineageGroupOf(enrollment.HarnessClient, line.Names.Model)
		}
		return nil
	})
	return lineages, err
}

const JudgmentRoleItemPrefix = "system-health-judgment-role-"

var judgmentRoleItemKind = healthItemKind{Prefix: JudgmentRoleItemPrefix, Code: "judgment_role_unbound"}

func judgmentRoleCauseKey(role domain.RoleName, reason string) string {
	return string(role) + "-" + contentaddr.Hex(contentaddr.Sum([]byte(reason)))[:12]
}

func JudgmentRoleOfCause(cause string) domain.RoleName {
	role, _, _ := strings.Cut(cause, "-")
	return domain.RoleName(role)
}

func judgmentRoleCause(role domain.RoleName, reason string) healthCause {
	cause := healthCause{
		Reason: fmt.Sprintf(
			"Judgment role %s has no admissible lineup line (%s). Its sites return their fail-safe until "+
				"it does. For a missing or inadmissible line, add or fix the %s line in the lineup (auth "+
				"adopt -judgment-model writes the baseline lines) and restart. For a stored credential that could not be "+
				"read, restore the host token entry or credential volume of the line's enrollment; the role "+
				"binds at its next call, or at a restart when nothing calls it.",
			role, reason, role),
		Posture: domain.HealthPostureAdvisory, Impairs: domain.ImpairedCapabilityNone,
	}
	if role == domain.RoleDriftAuditor {
		cause.Posture, cause.Impairs = domain.HealthPostureBlocking, domain.ImpairedCapabilityUnattendedAdmission
	}
	return cause
}

const InferenceLedgerItemPrefix = "system-health-inference-ledger-"

var inferenceLedgerItemKind = healthItemKind{Prefix: InferenceLedgerItemPrefix, Code: "inference_ledger_disabled"}

func inferenceLedgerCauseKey(cause string) string {
	return contentaddr.Hex(contentaddr.Sum([]byte(cause)))[:12]
}

func inferenceLedgerCause(cause string) healthCause {
	return healthCause{
		Reason: fmt.Sprintf(
			"The inference ledger is disabled (%s). Every judgment site returns its fail-safe until a start "+
				"loads it. The daemon leaves the file as it found it. For a file that cannot be decoded or "+
				"anchored, restore inference-budget.json in the daemon state directory and its anchor beside "+
				"the database, or remove both to start a new ledger, which discards the recorded budget usage "+
				"and audit debt. For a directory or file that cannot be created, read, or written, fix its "+
				"permissions or free the space. Then restart.", cause),
		Posture: domain.HealthPostureBlocking, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
	}
}

type healthSubject string

const LedgerHealthSubject healthSubject = "inference ledger"

type JudgmentRoleHealth struct {
	st     *store.Store
	now    func() time.Time
	logger *slog.Logger

	mu      sync.Mutex
	faulted map[healthSubject]bool
	failed  map[healthSubject]error
}

func NewJudgmentRoleHealth(st *store.Store, now func() time.Time, logger *slog.Logger) *JudgmentRoleHealth {
	return &JudgmentRoleHealth{
		st: st, now: now, logger: logger,
		faulted: map[healthSubject]bool{}, failed: map[healthSubject]error{},
	}
}

func (h *JudgmentRoleHealth) RoleUnbound(ctx context.Context, role domain.RoleName, reason string) {
	h.converge(ctx, healthSubject(role), true, func() error { return h.writeRole(ctx, role, true, reason) })
}

func (h *JudgmentRoleHealth) RoleResolved(ctx context.Context, role domain.RoleName) {
	h.converge(ctx, healthSubject(role), false, func() error { return h.writeRole(ctx, role, false, "") })
}

func (h *JudgmentRoleHealth) LedgerDisabled(ctx context.Context, cause string) {
	h.converge(ctx, LedgerHealthSubject, true, func() error { return h.writeLedger(ctx, true, cause) })
}

func (h *JudgmentRoleHealth) LedgerLoaded(ctx context.Context) {
	h.converge(ctx, LedgerHealthSubject, false, func() error { return h.writeLedger(ctx, false, "") })
}

func (h *JudgmentRoleHealth) converge(ctx context.Context, subject healthSubject, faulted bool, write func() error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if last, known := h.faulted[subject]; known && last == faulted {
		delete(h.failed, subject)
		return
	}
	if err := write(); err != nil {
		h.failed[subject] = err
		if h.logger != nil {
			h.logger.Warn("judgment health item not converged", "subject", subject, "error", err)
		}
		return
	}
	delete(h.failed, subject)
	h.faulted[subject] = faulted
}

func (h *JudgmentRoleHealth) Unwritten() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.failed) == 0 {
		return nil
	}
	subjects := slices.Sorted(maps.Keys(h.failed))
	names := make([]string, len(subjects))
	for i, subject := range subjects {
		names[i] = string(subject)
	}
	return fmt.Errorf("health item not written for %s: %w", strings.Join(names, ", "), h.failed[subjects[0]])
}

func CheckJudgmentRolesAtStartup(
	ctx context.Context, judgments *inference.Client, health *JudgmentRoleHealth, logger *slog.Logger,
) error {
	checks := judgments.CheckRoles(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, check := range checks {
		if check.Err != nil && logger != nil {
			logger.Warn("judgment role is unbound; its sites return their fail-safe",
				"role", check.Role, "error", check.Err)
		}
	}
	return health.Unwritten()
}

func (h *JudgmentRoleHealth) writeRole(ctx context.Context, role domain.RoleName, unbound bool, reason string) error {
	open, err := h.openCauses(ctx, judgmentRoleItemKind)
	if err != nil {
		return err
	}
	open = slices.DeleteFunc(open, func(cause string) bool { return JudgmentRoleOfCause(cause) != role })
	causes := map[string]healthCause{}
	var want []string
	if unbound {
		key := judgmentRoleCauseKey(role, reason)
		want, causes[key] = []string{key}, judgmentRoleCause(role, reason)
	}
	if slices.Equal(open, want) {
		return nil
	}
	return convergeHealthItems(ctx, h.st, judgmentRoleItemKind, causes,
		func(cause string) bool { return JudgmentRoleOfCause(cause) != role }, h.now())
}

func (h *JudgmentRoleHealth) writeLedger(ctx context.Context, disabled bool, cause string) error {
	open, err := h.openCauses(ctx, inferenceLedgerItemKind)
	if err != nil {
		return err
	}
	causes := map[string]healthCause{}
	var want []string
	if disabled {
		key := inferenceLedgerCauseKey(cause)
		want, causes[key] = []string{key}, inferenceLedgerCause(cause)
	}
	if slices.Equal(open, want) {
		return nil
	}
	return convergeHealthItems(ctx, h.st, inferenceLedgerItemKind, causes, nil, h.now())
}

func (h *JudgmentRoleHealth) openCauses(ctx context.Context, kind healthItemKind) ([]string, error) {
	var open []string
	err := h.st.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		for _, item := range items {
			rest, ok := strings.CutPrefix(string(item.ID), kind.Prefix)
			if !ok {
				continue
			}
			open = append(open, rest[:max(strings.LastIndexByte(rest, '-'), 0)])
		}
		return nil
	})
	return open, err
}
