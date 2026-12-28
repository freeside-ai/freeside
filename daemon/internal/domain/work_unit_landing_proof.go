package domain

import (
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type LandingMerge struct {
	Pull    PullMergeFact `json:"pull"`
	Parents []string      `json:"parents"`
	Tree    string        `json:"tree"`
	Through int64         `json:"through"`
}

func (m LandingMerge) Validate() error {
	if m.Pull.Validate() != nil || !m.Pull.Merged || len(m.Parents) != 2 || m.Parents[1] != m.Pull.HeadSHA ||
		m.Parents[0] == m.Parents[1] || !pathfold.ValidSHA1Hex(m.Parents[0]) || !pathfold.ValidSHA1Hex(m.Parents[1]) ||
		!pathfold.ValidSHA1Hex(m.Pull.MergeCommitSHA) || !pathfold.ValidSHA1Hex(m.Tree) || m.Through < 1 {
		return ErrAutomationDenied
	}
	return nil
}

type LandingTreeEntry struct {
	Mode   string `json:"mode"`
	Object string `json:"object"`
}

func (e LandingTreeEntry) valid() bool {
	return e == (LandingTreeEntry{}) || ((e.Mode == "100644" || e.Mode == "100755") && pathfold.ValidSHA1Hex(e.Object))
}

type LandingTreeChange struct {
	Path   string           `json:"path"`
	Before LandingTreeEntry `json:"before"`
	After  LandingTreeEntry `json:"after"`
}

type LandingStep struct {
	Attempt   Digest              `json:"attempt"`
	Tip       string              `json:"tip"`
	TipRecipe Digest              `json:"tip_recipe"`
	Head      string              `json:"head"`
	Tree      string              `json:"tree"`
	Changes   []LandingTreeChange `json:"changes"`
}

func (s LandingStep) Validate() error {
	if !automationDigests(s.Attempt, s.TipRecipe) || !pathfold.ValidSHA1Hex(s.Tree) ||
		!pathfold.ValidSHA1Hex(s.Head) || !pathfold.ValidSHA1Hex(s.Tip) || s.Head == s.Tip {
		return ErrAutomationDenied
	}
	return validateLandingChanges(s.Changes)
}

func validateLandingChanges(changes []LandingTreeChange) error {
	if len(changes) == 0 {
		return ErrAutomationDenied
	}
	last := ""
	for _, change := range changes {
		if !canonicalRepoPath(change.Path) || change.Path <= last || !change.Before.valid() || !change.After.valid() || change.Before == change.After {
			return ErrAutomationDenied
		}
		last = change.Path
	}
	return nil
}

type WorkUnitLandingProof struct {
	UnitID       WorkUnitID          `json:"unit_id"`
	Occurrence   Digest              `json:"occurrence"`
	Proposed     []LandingTreeChange `json:"proposed"`
	Exclusions   []string            `json:"exclusions"`
	Transitions  []Digest            `json:"transitions"`
	Merge        Digest              `json:"merge,omitempty"`
	MergeAttempt Digest              `json:"merge_attempt,omitempty"`
}

func (p WorkUnitLandingProof) Validate() error {
	if p.UnitID == "" || !automationDigests(p.Occurrence) || len(p.Transitions) == 0 || !automationDigests(p.Transitions...) || len(p.Exclusions) == 0 ||
		(p.Merge == "" && p.MergeAttempt == "") || (p.Merge != "" && !automationDigests(p.Merge)) ||
		(p.MergeAttempt != "" && !automationDigests(p.MergeAttempt)) {
		return ErrAutomationDenied
	}
	exclusions := ProtectedPathConfig{ExtraAutomationControlPatterns: p.Exclusions}
	if exclusions.Validate() != nil {
		return ErrAutomationDenied
	}
	return validateLandingChanges(p.Proposed)
}

func LandingApprovalDigest(
	event AutomationEvent, ready ReadyItemPRBinding, artifact LandingArtifact, proposed []LandingTreeChange,
) (Digest, error) {
	if err := validateLandingChanges(proposed); err != nil {
		return "", err
	}
	artifact.Proof = ""
	return AutomationDigest(struct {
		Event    AutomationEvent     `json:"event"`
		Ready    ReadyItemPRBinding  `json:"ready"`
		Artifact LandingArtifact     `json:"artifact"`
		Proposed []LandingTreeChange `json:"proposed"`
	}{event, ready, artifact, proposed})
}

func (t LandingTransition) CheckPolicy(bounds AutomationBounds) (Digest, error) {
	t.Verification, t.Review = "", ""
	return AutomationDigest(struct {
		Transition LandingTransition `json:"transition"`
		Bounds     AutomationBounds  `json:"bounds"`
	}{t, bounds})
}

func LandingReviewRecipe(profile AutomationTrustProfile, tip string) (Digest, error) {
	return AutomationDigest(struct {
		Review  ReviewSettings `json:"review"`
		Profile Digest         `json:"profile"`
		Tip     string         `json:"tip"`
	}{profile.Review, profile.ProfileDigest, tip})
}
