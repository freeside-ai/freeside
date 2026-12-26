package agentbaseline

import "github.com/freeside-ai/freeside/daemon/internal/domain"

const (
	ClaudeCodeHarnessBuild  = "claude-code 2.1.319"
	CodexHarnessBuild       = "codex-cli 0.162.1"
	AntigravityHarnessBuild = "agy 1.5.22"
)

const ClaudeCallHarnessBuild = "claude-code 2.1.267"

const (
	ClaudeWardAdapterBuild          = "claude_code_ward_v1"
	ClaudeCallAdapterBuild          = "claude_code_call_v2"
	ClaudeCallAdapterV1Build        = "claude_code_call_v1"
	CodexReviewAdapterBuild         = "codex_review_v2"
	CodexReviewAdapterV1Build       = "codex_review_v1"
	CodexImplementationAdapterBuild = "codex_implementation_v1"
	AntigravityReviewAdapterBuild   = "antigravity_review_v1"
)

const (
	ClaudeAdapterName              = ClaudeWardAdapterBuild
	ClaudeCallAdapterName          = ClaudeCallAdapterBuild
	CodexAdapterName               = CodexReviewAdapterBuild
	CodexImplementationAdapterName = CodexImplementationAdapterBuild
	DefaultClaudeRoute             = "anthropic_claude_subscription"
	DefaultCodexRoute              = "openai_chatgpt_codex"
)

func ClaudeWardAdapter() (domain.AdapterFragment, error) {
	return sealAdapter(domain.AdapterFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		AdapterBuild:    ClaudeWardAdapterBuild, HarnessBuild: ClaudeCodeHarnessBuild,
		ClientKind: domain.HarnessClientClaudeCode, Vendor: domain.AgentVendorClaude,
		LaunchCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
			domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput,
			domain.LaunchCapContextSeverance, domain.LaunchCapRouteStoreContract,
		),
		SendableEfforts: domain.ClaudeCodeSendableEfforts(),
	})
}

func ClaudeCallAdapter() (domain.AdapterFragment, error) {
	return claudeCallAdapter(ClaudeCallAdapterBuild, []domain.EffortLevel{
		domain.EffortHarnessDefault, domain.EffortLow, domain.EffortMedium, domain.EffortHigh, domain.EffortMax,
	})
}

func ClaudeCallAdapterV1() (domain.AdapterFragment, error) {
	return claudeCallAdapter(ClaudeCallAdapterV1Build, []domain.EffortLevel{domain.EffortHarnessDefault})
}

func claudeCallAdapter(build string, sendable []domain.EffortLevel) (domain.AdapterFragment, error) {
	return sealAdapter(domain.AdapterFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		AdapterBuild:    build, HarnessBuild: ClaudeCallHarnessBuild,
		ClientKind: domain.HarnessClientClaudeCode, Vendor: domain.AgentVendorClaude,
		LaunchCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput,
			domain.LaunchCapContextSeverance,
		),
		SendableEfforts: sendable,
	})
}

func CodexReviewAdapter() (domain.AdapterFragment, error) {
	return codexReviewAdapter(CodexReviewAdapterBuild, domain.CodexCLISendableEfforts())
}

func CodexReviewAdapterV1() (domain.AdapterFragment, error) {
	return codexReviewAdapter(CodexReviewAdapterV1Build, []domain.EffortLevel{domain.EffortHarnessDefault})
}

func codexReviewAdapter(build string, sendable []domain.EffortLevel) (domain.AdapterFragment, error) {
	return sealAdapter(domain.AdapterFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		AdapterBuild:    build, HarnessBuild: CodexHarnessBuild,
		ClientKind: domain.HarnessClientCodexCLI, Vendor: domain.AgentVendorCodex,
		LaunchCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
			domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
			domain.LaunchCapRouteStoreContract,
		),
		SendableEfforts: sendable,
	})
}

func AntigravityReviewAdapter() (domain.AdapterFragment, error) {
	return sealAdapter(domain.AdapterFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		AdapterBuild:    AntigravityReviewAdapterBuild, HarnessBuild: AntigravityHarnessBuild,
		ClientKind: domain.HarnessClientAntigravityCLI, Vendor: domain.AgentVendorAntigravity,
		LaunchCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
			domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
			domain.LaunchCapRouteStoreContract,
		),
		SendableEfforts: domain.AntigravityCLISendableEfforts(),
	})
}

func sealAdapter(adapter domain.AdapterFragment) (domain.AdapterFragment, error) {
	digest, err := adapter.ComputeDigest()
	if err != nil {
		return domain.AdapterFragment{}, err
	}
	adapter.Digest = digest
	return adapter, adapter.Validate()
}

func Adapters() ([]domain.AdapterFragment, error) {
	claude, err := ClaudeWardAdapter()
	if err != nil {
		return nil, err
	}
	codex, err := CodexReviewAdapter()
	if err != nil {
		return nil, err
	}
	codexV1, err := CodexReviewAdapterV1()
	if err != nil {
		return nil, err
	}
	codexWriter, err := CodexImplementationAdapter()
	if err != nil {
		return nil, err
	}
	antigravity, err := AntigravityReviewAdapter()
	if err != nil {
		return nil, err
	}
	antigravityWriter, err := AntigravityImplementationAdapter()
	if err != nil {
		return nil, err
	}
	return []domain.AdapterFragment{claude, codex, codexV1, codexWriter, antigravity, antigravityWriter}, nil
}
