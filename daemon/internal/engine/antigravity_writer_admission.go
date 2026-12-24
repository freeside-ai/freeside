package engine

import (
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var errAntigravityWriterRefused = errors.New(
	"an Antigravity writer is admitted only as the pinned implementer on a Google model and a sign-in the CLI holds")

func isAntigravityWriter(agent RoleAgent, launch domain.LaunchSpec) bool {
	return launch.Writer && agent.Enrollment.HarnessClient == domain.HarnessClientAntigravityCLI
}

func checkAntigravityWriterJoin(
	role domain.RoleName, agent RoleAgent, adapter domain.AdapterFragment, launch domain.LaunchSpec,
	class domain.RunnerBackendClass,
) (domain.AdmissionCheck, error) {
	if !isAntigravityWriter(agent, launch) {
		return "", nil
	}
	refuse := func(check domain.AdmissionCheck, format string, args ...any) (domain.AdmissionCheck, error) {
		return check, fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), errAntigravityWriterRefused)
	}
	if role != domain.RoleImplementer {
		return refuse(domain.AdmissionCheckAgentRole, "an Antigravity writer runs the implementer role, not %s", role)
	}
	pinned, err := agentbaseline.AntigravityImplementationAdapter()
	if err != nil {
		return domain.AdmissionCheckAgentLaunchCoverage, err
	}
	enrollment, identity, route, names := agent.Enrollment, agent.Identity, agent.Route, agent.Line.Names
	native, suffixed := domain.AntigravityModelEffort(names.Model)
	switch {
	case adapter.Digest != pinned.Digest:
		return refuse(domain.AdmissionCheckAgentLaunchCoverage,
			"adapter %s is not the pinned Antigravity implementation adapter %s", adapter.Digest, pinned.Digest)
	case class != domain.BackendCordonedHostProcess:
		return refuse(domain.AdmissionCheckAgentLaunchCoverage,
			"an Antigravity writer runs only under %s, not %s", domain.BackendCordonedHostProcess, class)
	case identity.Provider != domain.AuthProviderGoogle:
		return refuse(domain.AdmissionCheckAgentResolution,
			"identity %s is a %q identity, not a Google one", identity.ID, identity.Provider)
	case !enrollment.AuthMethod.SignsInPerHost():
		return refuse(domain.AdmissionCheckAgentResolution,
			"enrollment %s signs in by %q, not a sign-in the CLI holds on its host", enrollment.ID, enrollment.AuthMethod)
	case enrollment.CredentialMode != domain.CredentialSubscriptionContained:
		return refuse(domain.AdmissionCheckAgentResolution,
			"enrollment %s runs credential mode %q, not a contained subscription", enrollment.ID, enrollment.CredentialMode)
	case !strings.EqualFold(strings.TrimSpace(route.ServiceOperator), "google"),
		route.BillingMode != "subscription", route.FallbackPolicy != "fail_closed":
		return refuse(domain.AdmissionCheckAgentResolution,
			"route %s is not a Google subscription route that fails closed", enrollment.Route)
	case !runnerio.ACPModel(names.Model):
		return refuse(domain.AdmissionCheckAgentResolution, "model %q is not a Google model", names.Model)
	case suffixed && names.Effort != native:
		return refuse(domain.AdmissionCheckAgentResolution,
			"model %s runs at effort %s, not %q", names.Model, native, names.Effort)
	}
	return "", nil
}
