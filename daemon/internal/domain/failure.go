package domain

import (
	"fmt"
	"slices"
)

type FailureCause string

const (
	FailureCauseQuota                 FailureCause = "quota"
	FailureCauseCredentialExpired     FailureCause = "credential_expired" //nolint:gosec // G101 false positive: a cause name, not a credential.
	FailureCauseCredentialRevoked     FailureCause = "credential_revoked" //nolint:gosec // G101 false positive: a cause name, not a credential.
	FailureCauseServiceCapacity       FailureCause = "service_capacity"
	FailureCauseProviderUnavailable   FailureCause = "provider_unavailable"
	FailureCauseInvalidConfiguration  FailureCause = "invalid_configuration"
	FailureCauseContractContradiction FailureCause = "contract_contradiction"
	FailureCauseMemoryLimit           FailureCause = "memory_limit"
	FailureCauseInvalidEvidence       FailureCause = "invalid_evidence"
	FailureCauseHandoffCheck          FailureCause = "handoff_check"
	FailureCauseExportRejected        FailureCause = "export_rejected"
	FailureCauseBaseLeftBranch        FailureCause = "base_left_branch"
	FailureCauseUnknown               FailureCause = "unknown"
)

var AllFailureCauses = []FailureCause{
	FailureCauseQuota,
	FailureCauseCredentialExpired,
	FailureCauseCredentialRevoked,
	FailureCauseServiceCapacity,
	FailureCauseProviderUnavailable,
	FailureCauseInvalidConfiguration,
	FailureCauseContractContradiction,
	FailureCauseMemoryLimit,
	FailureCauseInvalidEvidence,
	FailureCauseHandoffCheck,
	FailureCauseExportRejected,
	FailureCauseBaseLeftBranch,
	FailureCauseUnknown,
}

func (c FailureCause) valid() bool {
	switch c {
	case FailureCauseQuota, FailureCauseCredentialExpired, FailureCauseCredentialRevoked,
		FailureCauseServiceCapacity, FailureCauseProviderUnavailable,
		FailureCauseInvalidConfiguration, FailureCauseContractContradiction,
		FailureCauseMemoryLimit, FailureCauseInvalidEvidence, FailureCauseHandoffCheck,
		FailureCauseExportRejected, FailureCauseBaseLeftBranch, FailureCauseUnknown:
		return true
	default:
		return false
	}
}

func (c FailureCause) Validate() error {
	if !c.valid() {
		return fmt.Errorf("failure cause %q: %w", c, ErrInvalidFailureCause)
	}
	return nil
}

func CanonicalFailureCause(status ExecutionOutcomeStatus, cause FailureCause) FailureCause {
	if status == ExecutionOutcomeFailed && cause == "" {
		return FailureCauseUnknown
	}
	return cause
}

type FailureDisposition string

const (
	FailureDispositionRetrySameAgent         FailureDisposition = "retry_same_agent"
	FailureDispositionAlternateAgentEligible FailureDisposition = "alternate_agent_eligible"
	FailureDispositionWait                   FailureDisposition = "wait"
	FailureDispositionAttention              FailureDisposition = "attention"
	FailureDispositionFailLoud               FailureDisposition = "fail_loud"
)

var AllFailureDispositions = []FailureDisposition{
	FailureDispositionRetrySameAgent,
	FailureDispositionAlternateAgentEligible,
	FailureDispositionWait,
	FailureDispositionAttention,
	FailureDispositionFailLoud,
}

func (d FailureDisposition) valid() bool {
	switch d {
	case FailureDispositionRetrySameAgent, FailureDispositionAlternateAgentEligible,
		FailureDispositionWait, FailureDispositionAttention, FailureDispositionFailLoud:
		return true
	default:
		return false
	}
}

type FailureFacts struct {
	Route      string
	UsagePool  string
	Alternates []FailureAlternate
}

type FailureAlternate struct {
	Agent           Digest
	Route           string
	UsagePool       string
	GenerationValid bool
}

func DecideFailureDisposition(cause FailureCause, facts FailureFacts) FailureDisposition {
	switch cause {
	case FailureCauseQuota:
		if facts.hasAlternate(cause) {
			return FailureDispositionAlternateAgentEligible
		}
		return FailureDispositionWait
	case FailureCauseCredentialExpired, FailureCauseCredentialRevoked:
		if facts.hasAlternate(cause) {
			return FailureDispositionAlternateAgentEligible
		}
		return FailureDispositionAttention
	case FailureCauseServiceCapacity:
		if facts.hasAlternate(cause) {
			return FailureDispositionAlternateAgentEligible
		}
		return FailureDispositionWait
	case FailureCauseProviderUnavailable:
		return FailureDispositionRetrySameAgent
	case FailureCauseInvalidConfiguration, FailureCauseInvalidEvidence, FailureCauseHandoffCheck,
		FailureCauseExportRejected, FailureCauseBaseLeftBranch, FailureCauseUnknown:
		return FailureDispositionAttention
	case FailureCauseContractContradiction:
		return FailureDispositionFailLoud
	case FailureCauseMemoryLimit:
		return FailureDispositionAttention
	}
	return FailureDispositionAttention
}

func (f FailureFacts) hasAlternate(cause FailureCause) bool {
	return slices.ContainsFunc(f.Alternates, func(a FailureAlternate) bool {
		_, ok := QualifyAlternate(cause, f, a)
		return ok
	})
}
