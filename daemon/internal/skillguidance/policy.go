package skillguidance

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

const (
	Repo      = "freeasinbird/free-skills"
	Ref       = "main"
	MaxMerges = 8
)

var ErrUnavailable = errors.New("guidance source temporarily unavailable")

type Policy struct {
	Holder       domain.AutomationHolder `json:"holder"`
	RepositoryID int64                   `json:"repository_id"`
	OwnerID      int64                   `json:"owner_id"`
	Anchor       string                  `json:"anchor"`
	Reviewer     int64                   `json:"reviewer"`
	Checks       map[string]int64        `json:"checks"`
	FreshSeconds int64                   `json:"fresh_seconds"`
	Release      domain.Digest           `json:"release"`
	Integration  domain.Digest           `json:"integration"`
	RecoveryKey  ed25519.PublicKey       `json:"recovery_key"`
}

func (p Policy) Channel() domain.AutomationSource {
	return domain.AutomationSource{RepositoryID: p.RepositoryID, Publisher: strconv.FormatInt(p.OwnerID, 10), ReviewedRef: "refs/heads/" + Ref, Origin: "https://github.com/" + Repo, Export: "skills/" + string(p.Holder.Scope.Role) + "/export"}
}

func (p Policy) Source() (domain.AutomationSource, error) {
	if p.Holder.Validate() != nil || p.RepositoryID <= 0 || p.OwnerID <= 0 || !pathfold.ValidSHA1Hex(p.Anchor) || p.Reviewer <= 0 || len(p.Checks) == 0 ||
		p.FreshSeconds < 600 || p.FreshSeconds > 86400 || !contentaddr.Valid(string(p.Release)) || !contentaddr.Valid(string(p.Integration)) || len(p.RecoveryKey) != ed25519.PublicKeySize {
		return domain.AutomationSource{}, ErrInvalid
	}
	for name, app := range p.Checks {
		if strings.TrimSpace(name) == "" || app <= 0 {
			return domain.AutomationSource{}, ErrInvalid
		}
	}
	id, err := domain.AutomationDigest(p)
	source := p.Channel()
	source.VersionPolicy = id
	return source, err
}

type Merge struct {
	Commit, Parent, Head, Tree string
	Number, ReviewID           int64
	Reviewer                   int64
	Checks                     map[string]int64
}

type Candidate struct {
	History []Merge
	Files   map[string][]byte
}

type Receipt struct {
	Snapshot, Manifest domain.Digest
	History            []Merge
	Verified           time.Time
	Expires            time.Time
	Epoch              string
}

func (p Policy) Reviewed(c Candidate, boundary string) bool {
	if len(c.History) == 0 || len(c.History) > MaxMerges {
		return false
	}
	seen := map[string]bool{}
	for i, m := range c.History {
		if !pathfold.ValidSHA1Hex(m.Commit) || !pathfold.ValidSHA1Hex(m.Parent) || !pathfold.ValidSHA1Hex(m.Head) || !pathfold.ValidSHA1Hex(m.Tree) ||
			seen[m.Commit] || m.Head == m.Parent || m.Commit == m.Parent || m.Commit == m.Head || m.Reviewer != p.Reviewer || m.Number <= 0 || m.ReviewID <= 0 ||
			(i > 0 && c.History[i-1].Parent != m.Commit) {
			return false
		}
		seen[m.Commit] = true
		for name := range p.Checks {
			if m.Checks[name] <= 0 {
				return false
			}
		}
	}
	last := c.History[len(c.History)-1]
	return last.Commit == boundary || (last.Parent == boundary && boundary != p.Anchor && !seen[boundary])
}

func (p Policy) Verify(c Candidate, boundary string) (domain.AutomationGuidance, error) {
	source, err := p.Source()
	if err != nil || !p.Reviewed(c, boundary) {
		return domain.AutomationGuidance{}, ErrInvalid
	}
	data, err := p.verifyFiles(c.Files)
	if err != nil {
		return domain.AutomationGuidance{}, err
	}
	return domain.AutomationGuidance{Source: source, Commit: c.History[0].Commit, Version: "1", Bytes: data, Digest: domain.Digest(contentaddr.Sum(data))}, nil
}

type Decision struct {
	Action      string        `json:"action"`
	Epoch       string        `json:"epoch"`
	Control     domain.Digest `json:"control"`
	Observation domain.Digest `json:"observation"`
	From        domain.Digest `json:"from"`
	To          domain.Digest `json:"to"`
	Reason      string        `json:"reason"`
	Evidence    domain.Digest `json:"evidence"`
	Approver    string        `json:"approver"`
}
type Authorization struct {
	Decision  Decision `json:"decision"`
	Signature []byte   `json:"signature"`
}

func (p Policy) Authorized(a Authorization, epoch string, control, observation, from domain.Digest) bool {
	d := a.Decision
	data, err := json.Marshal(d)
	return err == nil && d.Epoch == epoch && d.Control == control && d.Observation == observation && d.From == from && contentaddr.Valid(string(d.To)) &&
		(d.Action == "rollback" || d.Action == "reactivate") && strings.TrimSpace(d.Reason) != "" && strings.TrimSpace(d.Approver) != "" && d.Approver != p.Holder.Operator &&
		contentaddr.Valid(string(d.Evidence)) && len(p.RecoveryKey) == ed25519.PublicKeySize && ed25519.Verify(p.RecoveryKey, data, a.Signature)
}
