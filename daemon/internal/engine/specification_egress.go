package engine

import "github.com/freeside-ai/freeside/daemon/internal/domain"

func specificationEgressFitsClass(admission domain.ExecutionAdmission) bool {
	class := domain.RunnerBackendClass(admission.Backend)
	switch {
	case class == domain.BackendCordonedHostProcess:
		return admission.EgressProfile == domain.EgressHostOpen
	case !class.RunsUnderCordon():
		return admission.EgressProfile == domain.EgressProviderOnly
	default:
		return false
	}
}
