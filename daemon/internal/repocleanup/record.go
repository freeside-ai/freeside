package repocleanup

import (
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Obligation struct {
	Action  domain.AutomationAction `json:"action"`
	Child   int                     `json:"child,omitempty"`
	Tracker int                     `json:"tracker,omitempty"`
	Branch  string                  `json:"branch,omitempty"`
	Decision
	Effect    domain.Digest `json:"effect,omitempty"`
	Input     domain.Digest `json:"input,omitempty"`
	Unblocked []string      `json:"unblocked,omitempty"`
}

func (o Obligation) sameTarget(p Obligation) bool {
	return o.Action == p.Action && o.Child == p.Child && o.Tracker == p.Tracker && o.Branch == p.Branch
}

type Record struct {
	Occurrence  domain.Digest `json:"occurrence"`
	Policy      domain.Digest `json:"policy"`
	PR          int           `json:"pr"`
	Since       time.Time     `json:"since"`
	Checked     time.Time     `json:"checked"`
	Complete    bool          `json:"complete"`
	Obligations []Obligation  `json:"obligations"`
}

func (r Record) Valid(id domain.Digest, pr int, now time.Time) bool {
	if r.Occurrence != id || r.PR != pr || r.Since.IsZero() || r.Checked.Before(r.Since) || r.Checked.After(now) {
		return false
	}
	return !slices.ContainsFunc(r.Obligations, func(o Obligation) bool { return !o.Valid() })
}

func (r Record) Find(target Obligation) (Obligation, bool) {
	i := slices.IndexFunc(r.Obligations, target.sameTarget)
	if i < 0 {
		return target, false
	}
	return r.Obligations[i], true
}

func (r *Record) Set(o Obligation) {
	if i := slices.IndexFunc(r.Obligations, o.sameTarget); i >= 0 {
		r.Obligations[i] = o
		return
	}
	r.Obligations = append(r.Obligations, o)
}
