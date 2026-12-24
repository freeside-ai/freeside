package agentbaseline

import "github.com/freeside-ai/freeside/daemon/internal/domain"

const AntigravityImplementationAdapterBuild = "antigravity_implementation_v1"

func AntigravityImplementationAdapter() (domain.AdapterFragment, error) {
	return sealAdapter(domain.AdapterFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		AdapterBuild:    AntigravityImplementationAdapterBuild, HarnessBuild: AntigravityHarnessBuild,
		ClientKind: domain.HarnessClientAntigravityCLI, Vendor: domain.AgentVendorAntigravity,
		LaunchCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapMutationTools, domain.LaunchCapInstructionDelivery,
			domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
			domain.LaunchCapRouteStoreContract,
		),
		SendableEfforts: domain.AntigravityCLISendableEfforts(),
	})
}
