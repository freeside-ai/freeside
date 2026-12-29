package repocleanup

import (
	"path"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	policyVersion  = 1
	maxPolicyBytes = 64 << 10
	maxWaitHours   = 24 * 90
)

type TrackerRule struct {
	Label string `json:"label"`
}

type Policy struct {
	Version          int          `json:"version"`
	Trackers         *TrackerRule `json:"trackers"`
	RetargetChildren bool         `json:"retarget_children"`
	RemoveBranch     bool         `json:"remove_branch"`
	KeepBranches     []string     `json:"keep_branches"`
	ClosureWaitHours int          `json:"closure_wait_hours"`
}

func Parse(raw []byte, digest domain.Digest) (Policy, error) {
	var p Policy
	if contentaddr.Sum(raw) != string(digest) {
		return p, domain.ErrAutomationDenied
	}
	var stated map[string]any
	if strictjson.Decode(raw, &p, strictjson.RejectInvalidUTF8, maxPolicyBytes) != nil ||
		strictjson.Decode(raw, &stated, strictjson.RejectInvalidUTF8, maxPolicyBytes) != nil {
		return Policy{}, domain.ErrAutomationDenied
	}
	for _, name := range []string{"version", "trackers", "retarget_children", "remove_branch", "keep_branches", "closure_wait_hours"} {
		if _, ok := stated[name]; !ok {
			return Policy{}, domain.ErrAutomationDenied
		}
	}
	if !p.valid() {
		return Policy{}, domain.ErrAutomationDenied
	}
	return p, nil
}

func (p Policy) valid() bool {
	if p.Version != policyVersion || p.ClosureWaitHours < 1 || p.ClosureWaitHours > maxWaitHours || p.KeepBranches == nil {
		return false
	}
	if t := p.Trackers; t != nil && (t.Label == "" || strings.TrimSpace(t.Label) != t.Label || strings.ContainsAny(t.Label, ",\r\n")) {
		return false
	}
	for _, pattern := range p.KeepBranches {
		if _, err := path.Match(pattern, ""); err != nil || pattern == "" || strings.HasPrefix(pattern, "refs/") {
			return false
		}
	}
	return true
}

func (p Policy) Idle() bool {
	return p.Trackers == nil && !p.RetargetChildren && !p.RemoveBranch
}

func (p Policy) keeps(ref string) bool {
	branch := strings.TrimPrefix(ref, "refs/heads/")
	for _, pattern := range p.KeepBranches {
		if ok, err := path.Match(pattern, branch); err != nil || ok {
			return true
		}
	}
	return false
}

func (p Policy) Permits(e domain.AutomationEffect) bool {
	switch {
	case e.Action == domain.RetargetPR:
		return p.RetargetChildren
	case e.Action == domain.EditTracker:
		return p.Trackers != nil
	case e.Action == domain.RemoveBranch && e.Branch != nil:
		return p.RemoveBranch && !p.keeps(*e.Branch)
	}
	return false
}

func (p Policy) deadline(since time.Time) time.Time {
	return since.Add(time.Duration(p.ClosureWaitHours) * time.Hour)
}
