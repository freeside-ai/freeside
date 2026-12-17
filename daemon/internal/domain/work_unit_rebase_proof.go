package domain

import (
	"fmt"
	"time"
	"unicode/utf8"
)

const WorkUnitRebaseProofDetailLimit = 512

type WorkUnitRebaseProof struct {
	UnitID          WorkUnitID `json:"unit_id"`
	RepositoryID    int64      `json:"repository_id"`
	PRNumber        int        `json:"pr_number"`
	ReviewedBaseSHA string     `json:"reviewed_base_sha"`
	ReviewedHeadSHA string     `json:"reviewed_head_sha"`
	ProvenHeadSHA   string     `json:"proven_head_sha"`
	ReviewedTreeSHA string     `json:"reviewed_tree_sha,omitempty"`
	LandingBaseSHA  string     `json:"landing_base_sha,omitempty"`
	LandingTreeSHA  string     `json:"landing_tree_sha,omitempty"`
	Proven          bool       `json:"proven"`
	Detail          string     `json:"detail,omitempty"`
	RecordedAt      time.Time  `json:"recorded_at"`
}

func (p WorkUnitRebaseProof) Validate() error {
	if p.UnitID == "" {
		return fmt.Errorf("work unit rebase proof unit_id: %w", ErrEmptyID)
	}
	for name, v := range map[string]string{
		"reviewed_base_sha": p.ReviewedBaseSHA, "reviewed_head_sha": p.ReviewedHeadSHA,
		"proven_head_sha": p.ProvenHeadSHA,
	} {
		if v == "" {
			return fmt.Errorf("work unit rebase proof %s %s: %w", p.UnitID, name, ErrEmptyField)
		}
	}
	if p.RepositoryID <= 0 {
		return fmt.Errorf("work unit rebase proof %s repository_id %d: %w",
			p.UnitID, p.RepositoryID, ErrNonPositive)
	}
	if p.PRNumber <= 0 {
		return fmt.Errorf("work unit rebase proof %s pr_number %d: %w", p.UnitID, p.PRNumber, ErrNonPositive)
	}
	if p.ProvenHeadSHA == p.ReviewedHeadSHA {
		return fmt.Errorf("work unit rebase proof %s evaluates the reviewed head itself: %w",
			p.UnitID, ErrRebaseProofInconsistent)
	}
	if p.Proven && (p.ReviewedTreeSHA == "" || p.Detail != "") {
		return fmt.Errorf("work unit rebase proof %s proven with tree %q and detail %q: %w",
			p.UnitID, p.ReviewedTreeSHA, p.Detail, ErrRebaseProofInconsistent)
	}
	if (p.LandingBaseSHA == "") != (p.LandingTreeSHA == "") {
		return fmt.Errorf("work unit rebase proof %s names landing base %q with tree %q: %w",
			p.UnitID, p.LandingBaseSHA, p.LandingTreeSHA, ErrRebaseProofInconsistent)
	}
	if p.LandingBaseSHA != "" && (p.ReviewedTreeSHA == "" || p.LandingBaseSHA == p.ReviewedBaseSHA ||
		p.LandingBaseSHA == p.ReviewedHeadSHA || p.LandingBaseSHA == p.ProvenHeadSHA) {
		return fmt.Errorf("work unit rebase proof %s landing base %q is not a newer base: %w",
			p.UnitID, p.LandingBaseSHA, ErrRebaseProofInconsistent)
	}
	if !p.Proven && p.Detail == "" {
		return fmt.Errorf("work unit rebase proof %s refused without a detail: %w",
			p.UnitID, ErrRebaseProofInconsistent)
	}
	if len(p.Detail) > WorkUnitRebaseProofDetailLimit || !utf8.ValidString(p.Detail) {
		return fmt.Errorf("work unit rebase proof %s detail is not bounded UTF-8: %w",
			p.UnitID, ErrRebaseProofInconsistent)
	}
	if p.RecordedAt.IsZero() {
		return fmt.Errorf("work unit rebase proof %s recorded_at: %w", p.UnitID, ErrMissingTimestamp)
	}
	if p.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("work unit rebase proof %s recorded_at: %w", p.UnitID, ErrTimestampNotUTC)
	}
	return nil
}
