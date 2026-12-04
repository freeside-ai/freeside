package fake

import (
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func cloneStageResult(r exec.StageResult) exec.StageResult {
	r.Artifacts = slices.Clone(r.Artifacts)
	r.Usage = slices.Clone(r.Usage)
	if refusal := r.QuotaRefusal; refusal != nil {
		clone := *refusal
		if refusal.ResetsAt != nil {
			clone.ResetsAt = new(*refusal.ResetsAt)
		}
		r.QuotaRefusal = &clone
	}
	return r
}

func cloneReviewResult(r exec.ReviewResult) exec.ReviewResult {
	r.Findings = slices.Clone(r.Findings)
	r.Usage = slices.Clone(r.Usage)
	for i := range r.Findings {
		if loc := r.Findings[i].Location; loc != nil {
			clone := *loc
			r.Findings[i].Location = &clone
		}
	}
	return r
}

func cloneReviewRequest(r exec.ReviewRequest) exec.ReviewRequest {
	r.Verification.ArtifactDigests = slices.Clone(r.Verification.ArtifactDigests)
	r.Instructions.RepositorySources = slices.Clone(r.Instructions.RepositorySources)
	if r.Instructions.HostDigest != nil {
		digest := *r.Instructions.HostDigest
		r.Instructions.HostDigest = &digest
	}
	r.Admission.AgentBinding.EffectiveEgress = slices.Clone(r.Admission.AgentBinding.EffectiveEgress)
	return r
}
