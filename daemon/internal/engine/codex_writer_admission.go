package engine

import (
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var errCodexWriterRefused = errors.New("a Codex writer is admitted only as the pinned implementer on a ChatGPT subscription")

var errCodexWriterHostRefused = errors.New("a Codex writer runs only on the daemon host")

func isCodexWriter(agent RoleAgent, launch domain.LaunchSpec) bool {
	return launch.Writer && agent.Enrollment.HarnessClient == domain.HarnessClientCodexCLI
}

func ValidateWriterJoin(
	role domain.RoleName, agent RoleAgent, adapter domain.AdapterFragment, launch domain.LaunchSpec,
) error {
	_, err := checkCodexWriterJoin(role, agent, adapter, launch)
	return err
}

func checkCodexWriterJoin(
	role domain.RoleName, agent RoleAgent, adapter domain.AdapterFragment, launch domain.LaunchSpec,
) (domain.AdmissionCheck, error) {
	if !isCodexWriter(agent, launch) {
		return "", nil
	}
	refuse := func(check domain.AdmissionCheck, format string, args ...any) (domain.AdmissionCheck, error) {
		return check, fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), errCodexWriterRefused)
	}
	if role != domain.RoleImplementer {
		return refuse(domain.AdmissionCheckAgentRole, "a Codex writer runs the implementer role, not %s", role)
	}
	pinned, err := agentbaseline.CodexImplementationAdapter()
	if err != nil {
		return domain.AdmissionCheckAgentLaunchCoverage, err
	}
	if adapter.Digest != pinned.Digest {
		return refuse(domain.AdmissionCheckAgentLaunchCoverage,
			"adapter %s is not the pinned Codex implementation adapter %s", adapter.Digest, pinned.Digest)
	}
	enrollment, identity := agent.Enrollment, agent.Identity
	switch {
	case identity.Provider != domain.AuthProviderOpenAI:
		return refuse(domain.AdmissionCheckAgentResolution,
			"identity %s is a %q identity, not an OpenAI one", identity.ID, identity.Provider)
	case enrollment.AuthMethod != domain.AuthMethodOAuth:
		return refuse(domain.AdmissionCheckAgentResolution,
			"enrollment %s signs in by %q, not a ChatGPT OAuth login", enrollment.ID, enrollment.AuthMethod)
	case enrollment.CredentialMode != domain.CredentialSubscriptionContained:
		return refuse(domain.AdmissionCheckAgentResolution,
			"enrollment %s runs credential mode %q, not a contained subscription", enrollment.ID, enrollment.CredentialMode)
	case !enrollment.SupportsReadOnlyAuthSnapshot:
		return refuse(domain.AdmissionCheckAgentResolution,
			"enrollment %s cannot hand a run a read-only snapshot of its login", enrollment.ID)
	}
	route, err := agentbaseline.CodexSubscriptionRoute(agent.Route.TermsBasisDate)
	if err != nil {
		return refuse(domain.AdmissionCheckAgentResolution, "route %s: %v", enrollment.Route, err)
	}
	if agent.Route.Digest != route.Digest {
		return refuse(domain.AdmissionCheckAgentResolution,
			"route %s is not the ChatGPT subscription route", enrollment.Route)
	}
	return "", nil
}

func checkCodexWriterClass(agent RoleAgent, launch domain.LaunchSpec, class domain.RunnerBackendClass) error {
	if !isCodexWriter(agent, launch) || class == domain.BackendCordonedHostProcess {
		return nil
	}
	return fmt.Errorf("a Codex writer runs only under %s, not %s: %w",
		domain.BackendCordonedHostProcess, class, errCodexWriterRefused)
}

func checkCodexWriterHost(agent RoleAgent, launch domain.LaunchSpec, host domain.ExecutionHostID) error {
	if !isCodexWriter(agent, launch) || host == domain.DaemonHostID {
		return nil
	}
	return fmt.Errorf("a Codex writer runs only on %s, not %s: %w: %w",
		domain.DaemonHostID, host, errCodexWriterHostRefused, errCodexWriterRefused)
}
