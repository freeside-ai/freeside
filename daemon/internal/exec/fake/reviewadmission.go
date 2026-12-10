package fake

import (
	"context"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ReviewAdmissionAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func ReviewAdmission(
	role domain.RoleName, runID domain.RunID, id domain.InvocationID,
) domain.ReviewAdmission {
	digest := func(fill string) domain.Digest {
		addr, _ := contentaddr.FromHex(strings.Repeat(fill, 64))
		return domain.Digest(addr)
	}
	admission := domain.ReviewAdmission{
		InvocationID: id, RunID: runID, Role: role,
		AuthIdentityID: "fake-review-identity", LineageGroup: "fake",
		AgentBinding: domain.AdmissionAgentBinding{
			AgentDigest: digest("a"), LaunchDigest: digest("b"), TreatmentDigest: digest("d"),
			PricingRevision: "fake-pricing", LineupRevision: digest("c"),
			EnrollmentID: "fake-review-enrollment", EnrollmentGeneration: 1,
			StoreManifestDigest: new(digest("9")),
			EffectiveEgress:     []string{"review.fake.example:443"},
			RouteModelID:        "fake", RequestedEffort: domain.EffortHigh, NativeEffort: "review-v1",
			SelectionSource: domain.AgentSelectionSourceLineup,
			HarnessClient:   domain.HarnessClientCodexCLI, LineageGroup: "fake",
		},
		AdmittedAt: ReviewAdmissionAt,
	}
	if role == domain.RoleShadowReviewer {
		admission.AuthIdentityID, admission.LineageGroup = "fake-shadow-identity", "fake-shadow"
		admission.AgentBinding.LineageGroup = "fake-shadow"
		admission.AgentBinding.AgentDigest = digest("e")
		admission.AgentBinding.EnrollmentID = "fake-shadow-enrollment"
	}
	return admission
}

func ReviewIdentities() []domain.AuthIdentity {
	return []domain.AuthIdentity{
		{ID: "fake-review-identity", Provider: domain.AuthProviderOpenAI},
		{ID: "fake-shadow-identity", Provider: domain.AuthProviderOpenAI},
	}
}

func RecordAdmission(
	role domain.RoleName, runID domain.RunID, id domain.InvocationID,
) *domain.ReviewAdmission {
	admission := ReviewAdmission(role, runID, id)
	return &admission
}

func SeededReviewAdmission(
	runID domain.RunID, id domain.InvocationID,
) *domain.ReviewAdmission {
	admission := ReviewAdmission(domain.RoleReviewer, runID, id)
	admission.LineageGroup, admission.AgentBinding.LineageGroup = "openai", "openai"
	admission.AgentBinding.RouteModelID, admission.AgentBinding.NativeEffort = "gpt-codex", "high"
	return &admission
}

func AdmitReview(
	_ context.Context, role domain.RoleName, runID domain.RunID,
	id domain.InvocationID, class domain.RunnerBackendClass, _ time.Time,
) (domain.ReviewAdmission, error) {
	admission := ReviewAdmission(role, runID, id)
	if class == domain.BackendCordonedHostProcess {
		admission.RunnerClass, admission.ExecutionHostID = class, domain.DaemonHostID
	}
	return admission, nil
}
