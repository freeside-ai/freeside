package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ReviewRole struct {
	Role            domain.RoleName
	PromptName      string
	PromptDigest    domain.Digest
	HarnessClient   domain.HarnessClientKind
	Vendor          domain.AgentVendor
	EffectiveEgress []string
	ValidModel      func(string) bool
}

type ReviewRoleAgent struct {
	RoleAgent
	Model, NativeEffort string

	launch domain.LaunchSpec
}

type ReviewAdmitter func(
	ctx context.Context, role domain.RoleName, runID domain.RunID,
	invocationID domain.InvocationID, class domain.RunnerBackendClass, admittedAt time.Time,
) (domain.ReviewAdmission, error)

func CheckReviewRole(
	ctx context.Context, st *store.Store, tree agenttree.Tree,
	launch func(domain.RoleName) (domain.LaunchSpec, error),
	spec ReviewRole, runID domain.RunID, now time.Time,
) (ReviewRoleAgent, error) {
	role := spec.Role
	refuse := func(format string, args ...any) (ReviewRoleAgent, error) {
		return ReviewRoleAgent{}, fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), ErrAgentNotAdmissible)
	}
	if role != domain.RoleReviewer && role != domain.RoleShadowReviewer {
		return refuse("role %s is not a review role", role)
	}
	var (
		agent  ReviewRoleAgent
		line   domain.TaskLine
		found  bool
		marked error
	)
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if runID != "" && role.TaskLineEligible() {
			if line, found, err = RunTaskLine(ctx, tx, tree, runID, role); err != nil {
				return err
			}
		}
		if found {
			agent.RoleAgent, err = resolveLineAgent(ctx, tx, tree, role, line, domain.DaemonHostID)
		} else {
			agent.RoleAgent, err = resolveRoleLine(ctx, tx, tree, role, domain.DaemonHostID)
		}
		if err != nil {
			return fmt.Errorf("role %s: %w", role, err)
		}
		if err := agent.requireUnmarked(ctx, tx); err != nil {
			if !errors.Is(err, domain.ErrGenerationIntegrityMarked) {
				return fmt.Errorf("role %s: %w", role, err)
			}
			marked = fmt.Errorf("role %s: %w", role, err)
		}
		return nil
	})
	if err != nil {
		return ReviewRoleAgent{}, errors.Join(ErrAgentNotAdmissible, err)
	}
	if found {
		refuseRole := refuse
		refuse = func(format string, args ...any) (ReviewRoleAgent, error) {
			return refuseRole("task line %s: "+format, append([]any{line.ID}, args...)...)
		}
	}
	if agent.Line.PromptName != spec.PromptName || agent.Line.PromptDigest != spec.PromptDigest {
		return refuse("the lineup selects prompt %s %s, this daemon reviews with %s %s",
			agent.Line.PromptName, agent.Line.PromptDigest, spec.PromptName, spec.PromptDigest)
	}
	if agent.Enrollment.HarnessClient != spec.HarnessClient {
		return refuse("%s runs harness client %s, the %s source drives %s",
			agent.describe(), agent.Enrollment.HarnessClient, role, spec.HarnessClient)
	}
	if agent.Enrollment.RefreshStrategy != domain.RefreshOnDemand {
		if err := domain.ValidateGenerationExpiryMargin(agent.Enrollment, agent.Generation, now, 0); err != nil {
			return refuse("%v", err)
		}
	}
	if agent.launch, err = launch(role); err != nil {
		return refuse("launch: %v", err)
	}
	adapter, err := tree.AdapterForLaunch(
		agent.Enrollment.HarnessClient, agent.launch, agent.Line.Names.Effort,
		domain.LaunchCapAuxiliaryInferenceControl,
	)
	if err != nil {
		return refuse("%v", hideCause(agent.label, "no one adapter launches its selection", err))
	}
	if adapter.Vendor != spec.Vendor {
		return refuse("%s launches on a %s adapter, the %s source consumes %s instructions",
			agent.describe(), adapter.Vendor, role, spec.Vendor)
	}
	if agent.RoleAgent, err = agent.Select(adapter); err != nil {
		return refuse("%v", err)
	}
	agent.Model, agent.NativeEffort = agent.Selection.LaunchValues(adapter.ClientKind)
	if agent.Model == "" {
		return refuse("%s names the native-default model, and a review launch always passes one", agent.describe())
	}
	if agent.NativeEffort == "" {
		return refuse("%s names the harness-default effort, which sends none, and a review launch always passes one",
			agent.describe())
	}
	if spec.ValidModel != nil && !spec.ValidModel(agent.Model) {
		return refuse("%s names a model the review launch cannot pass as one argument", agent.describe())
	}
	if marked != nil {
		return agent, errors.Join(ErrAgentNotAdmissible, marked)
	}
	return agent, nil
}

func (s AgentSelection) AdmitReview(
	ctx context.Context, st *store.Store, spec ReviewRole, runID domain.RunID,
	invocationID domain.InvocationID, class domain.RunnerBackendClass, admittedAt time.Time,
) (domain.ReviewAdmission, error) {
	refuse := func(err error) (domain.ReviewAdmission, error) {
		return domain.ReviewAdmission{}, fmt.Errorf("admission snapshot: %w: %w", err, ErrAgentNotAdmissible)
	}
	if runID == "" {
		return refuse(errors.New("a review is admitted for a run"))
	}
	if err := s.routeBeforeAdmission(ctx, st, runID, spec.Role, admittedAt); err != nil {
		return domain.ReviewAdmission{}, fmt.Errorf("admission snapshot: %w", err)
	}
	return s.admitReview(ctx, st, spec, runID, nil, invocationID, class, admittedAt)
}

func (s AgentSelection) admitReview(ctx context.Context, st *store.Store, spec ReviewRole, runID domain.RunID, occurrence *domain.OccurrenceReview, invocationID domain.InvocationID, class domain.RunnerBackendClass, admittedAt time.Time) (domain.ReviewAdmission, error) {
	refuse := func(err error) (domain.ReviewAdmission, error) {
		return domain.ReviewAdmission{}, fmt.Errorf("admission snapshot: %w: %w", err, ErrAgentNotAdmissible)
	}
	agent, err := CheckReviewRole(ctx, st, s.Tree, s.Launch, spec, runID, admittedAt)
	if err != nil {
		return domain.ReviewAdmission{}, err
	}
	if occurrence != nil && (agent.Route.BillingMode != "subscription" || agent.Enrollment.CredentialMode != domain.CredentialSubscriptionContained) {
		return refuse(domain.ErrAutomationDenied)
	}
	var host domain.ExecutionHostID
	switch class {
	case domain.BackendFreshVMReadOnlyVolumeHandoff:
		class = ""
	case domain.BackendCordonedHostProcess:
		if err := CheckCordonedReviewCoverage(ctx, st, agent); err != nil {
			return domain.ReviewAdmission{}, err
		}
		host = domain.DaemonHostID
	default:
		return refuse(fmt.Errorf("a review runs under %s or %s, not %q",
			domain.BackendFreshVMReadOnlyVolumeHandoff, domain.BackendCordonedHostProcess, class))
	}
	binding, err := selectionBinding(agent.RoleAgent, agent.launch, s.LineupRevision, spec.EffectiveEgress)
	if err != nil {
		return refuse(err)
	}
	admission, err := domain.NewReviewAdmission(domain.ReviewAdmission{
		Automation: occurrence, InvocationID: invocationID, RunID: runID, Role: spec.Role,
		AuthIdentityID: agent.Identity.ID, LineageGroup: binding.LineageGroup,
		AgentBinding: binding, AdmittedAt: admittedAt,
		RunnerClass: class, ExecutionHostID: host,
	})
	if err != nil {
		return refuse(err)
	}
	if err := domain.ValidateReviewAdmissionDerivations(
		admission, agent.Selection, agent.Adapter, agent.Route, agent.launch,
		agent.Enrollment, agent.Generation, agent.Identity,
	); err != nil {
		return refuse(err)
	}
	return admission, nil
}

func CheckCordonedReviewCoverage(ctx context.Context, st *store.Store, agent ReviewRoleAgent) error {
	stage := agent.launch.Stage
	refused := domain.AdmissionRefusal{
		Check: domain.AdmissionCheckAgentLaunchCoverage, Agent: agent.refusalAgent(),
		LaunchStage: &stage, LaunchDigest: &agent.launch.Digest,
	}
	refuse := func(format string, args ...any) error {
		return &AgentAdmissionRefusal{Refusal: refused, err: fmt.Errorf(
			"%s: %s: %w", agent.describe(), fmt.Sprintf(format, args...), ErrAgentNotAdmissible)}
	}
	var (
		conformance domain.AdapterConformance
		proved      bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		conformance, proved, err = tx.LatestAdapterConformance(
			ctx, agent.Adapter.Digest, domain.BackendCordonedHostProcess, &stage)
		return err
	}); err != nil {
		return fmt.Errorf("read adapter %s conformance: %w", agent.Adapter.Digest, err)
	}
	if !proved {
		return refuse("adapter %s has no conformance record for the %s launch under %s",
			agent.Adapter.Digest, stage, domain.BackendCordonedHostProcess)
	}
	if err := domain.ValidateAdapterLaunchCoverage(
		conformance, agent.Adapter.Digest, domain.BackendCordonedHostProcess, agent.launch,
		domain.LaunchCapAuxiliaryInferenceControl,
	); err != nil {
		return refuse("%v", err)
	}
	return nil
}
