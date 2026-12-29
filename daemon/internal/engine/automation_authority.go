package engine

import (
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance"
)

type AutomationAssignment struct {
	Generation       int64
	Landing, Cleanup string
}

func (a AutomationAssignment) role(r domain.AutomationRole) string {
	if r == domain.LandApprovedPRs {
		return a.Landing
	}
	return a.Cleanup
}

type AutomationInstall struct {
	Machine                string
	Lander, Fixer, Cleanup int
	LockAbsent, Stopped    bool
	Pending                []int
}

type AutomationRelease struct {
	Role                        domain.AutomationRole
	Generation                  int64
	PR                          int
	Head, LiveHead, MergeCommit string
	Merged                      bool
	To                          string
}

func AutomationEpisode(repository int64, role domain.AutomationRole, pr int, episode string) (domain.Digest, error) {
	return domain.AutomationDigest(struct {
		Repository int64
		Role       domain.AutomationRole
		PR         int
		Episode    string
	}{repository, role, pr, episode})
}

func (r AutomationRelease) RepairSlot(generation int64) bool {
	return r.Role == domain.LandApprovedPRs && r.Generation == generation && r.PR > 0 &&
		pathfold.ValidSHA1Hex(r.Head) && r.Head == r.LiveHead && r.To == "standalone" && !r.Merged && r.MergeCommit == ""
}

type AutomationHandover struct {
	PreviousTransfer                                          domain.Digest
	Previous, Current, LanderRead, CleanupRead                AutomationAssignment
	Old, Next                                                 domain.AutomationHolder
	Blob, RemoteBlob                                          string
	Cutoff                                                    time.Time
	ReplayFrom                                                int64
	InventoryComplete, Excluded, CredentialsRetired           bool
	Drained, Reconciled                                       bool
	RetainedVerified, TransfersComplete                       bool
	Installations                                             []AutomationInstall
	Releases                                                  []AutomationRelease
	Confirmed, PendingApprovals, HandBacks, UnfinishedCleanup []domain.Digest
}

func (t AutomationHandover) Transfer(now time.Time) (*domain.AutomationTransfer, error) {
	a, b := t.Previous, t.Current
	r := t.Next.Scope.Role
	if t.Next.Validate() != nil || b.Generation <= a.Generation || b.Generation != t.Next.Generation || b.Generation > 999999999999999 ||
		a.Generation < 0 || (a.Generation == 0 && (a.Landing != "standalone" || a.Cleanup != "standalone" || b.Generation != 1)) ||
		!pathfold.ValidSHA1Hex(t.Blob) || t.Blob != t.RemoteBlob || t.LanderRead != b || t.CleanupRead != b ||
		!t.InventoryComplete || len(t.Installations) == 0 || !t.Excluded || !t.CredentialsRetired || !t.Drained || !t.Reconciled ||
		!t.RetainedVerified || !t.TransfersComplete || t.Cutoff.Unix() <= 0 || t.Cutoff.After(now) ||
		t.Confirmed == nil || t.PendingApprovals == nil || t.HandBacks == nil || t.UnfinishedCleanup == nil {
		return nil, domain.ErrAutomationDenied
	}
	if t.ReplayFrom < 0 || t.ReplayFrom >= t.Cutoff.Unix() ||
		(t.ReplayFrom == 0 && !t.Standalone() && ((r == domain.LandApprovedPRs && len(t.PendingApprovals) > 0) || (r == domain.MergeCleanup && len(t.UnfinishedCleanup) > 0))) {
		return nil, domain.ErrAutomationDenied
	}
	for _, name := range []string{a.Landing, a.Cleanup, b.Landing, b.Cleanup} {
		if name != "standalone" && name != "freeside" {
			return nil, domain.ErrAutomationDenied
		}
	}
	if (r == domain.LandApprovedPRs && a.Cleanup != b.Cleanup) || (r == domain.MergeCleanup && a.Landing != b.Landing) {
		return nil, domain.ErrAutomationDenied
	}
	if a.role(r) == "freeside" {
		if t.Old.Validate() != nil || t.Old.Scope.RepositoryID != t.Next.Scope.RepositoryID || t.Old.Scope.Role != r || t.Old.Generation > a.Generation {
			return nil, domain.ErrAutomationDenied
		}
	} else if t.Old != (domain.AutomationHolder{}) || b.role(r) != "freeside" {
		return nil, domain.ErrAutomationDenied
	}
	transferred := map[int]bool{}
	seen := map[domain.AutomationRole]map[int]bool{domain.LandApprovedPRs: {}, domain.MergeCleanup: {}}
	for _, list := range [][]domain.Digest{t.Confirmed, t.PendingApprovals, t.HandBacks, t.UnfinishedCleanup} {
		for _, d := range list {
			if !contentaddr.Valid(string(d)) {
				return nil, domain.ErrAutomationDenied
			}
		}
	}
	for _, v := range t.Releases {
		if !slices.Contains(domain.AllAutomationRoles, v.Role) || seen[v.Role][v.PR] || v.Generation != b.Generation || v.PR <= 0 || !pathfold.ValidSHA1Hex(v.Head) || v.Head != v.LiveHead || b.role(v.Role) != "freeside" {
			return nil, domain.ErrAutomationDenied
		}
		seen[v.Role][v.PR] = true
		switch v.Role {
		case domain.LandApprovedPRs:
			if !v.RepairSlot(b.Generation) {
				return nil, domain.ErrAutomationDenied
			}
		case domain.MergeCleanup:
			if v.To != "freeside" || !v.Merged || !pathfold.ValidSHA1Hex(v.MergeCommit) {
				return nil, domain.ErrAutomationDenied
			}
			digest, err := AutomationEpisode(t.Next.Scope.RepositoryID, v.Role, v.PR, v.MergeCommit)
			if err != nil || !slices.Contains(t.UnfinishedCleanup, digest) {
				return nil, domain.ErrAutomationDenied
			}
			transferred[v.PR] = true
		}

	}
	for _, i := range t.Installations {
		if i.Machine == "" || i.Lander != 1 || i.Fixer != 1 || i.Cleanup != 1 || !i.LockAbsent || !i.Stopped || i.Pending == nil {
			return nil, domain.ErrAutomationDenied
		}
		for _, pr := range i.Pending {
			if !transferred[pr] {
				return nil, domain.ErrAutomationDenied
			}
		}
	}
	id, err := domain.AutomationDigest(t)
	if err != nil {
		return nil, err
	}
	return &domain.AutomationTransfer{Cutoff: t.Cutoff, Exclusion: id, Confirmed: t.Confirmed, Outstanding: slices.Concat(t.PendingApprovals, t.HandBacks, t.UnfinishedCleanup)}, nil
}

func (t AutomationHandover) Retains(h domain.AutomationHolder) bool {
	return t.Next.Scope.RepositoryID == h.Scope.RepositoryID && t.Next.Scope.Role != h.Scope.Role && t.Current.role(h.Scope.Role) == "freeside" && t.Previous.Generation >= h.Generation
}

func (t AutomationHandover) Standalone() bool {
	return t.Current.role(t.Next.Scope.Role) == "standalone"
}

var AutomationControlPaths = []string{
	".freeside/verify.json", "prompts/**", "policy/**", "docs/plan.md", "docs/decisions/**", "docs/agent-workflow.md", "docs/coordination.md",
	"docs/tracker-format.md", "docs/tier-a-paths.md", "skills/**", ".githooks/**", "scripts/**", "app/scripts/**", "mise.toml", "mise.lock",
}

type AutomationChanges struct {
	Complete             bool
	Proposed, Integrated []domain.LandingTreeChange
}

func (c AutomationChanges) Permitted(exclusions, scope []string) bool {
	return c.Complete && LandingChangesPermitted(c.Proposed, exclusions, scope) && LandingChangesPermitted(c.Integrated, exclusions, scope)
}

func LandingChangesPermitted(changes []domain.LandingTreeChange, exclusions, scope []string) bool {
	if len(changes) == 0 || len(exclusions) == 0 {
		return false
	}
	last := ""
	for _, v := range changes {
		if !fs.ValidPath(v.Path) || v.Path == "." || strings.ContainsAny(v.Path, "\\\x00") || v.Path <= last || v.Before == v.After ||
			!importer.MatchesAllowlist(scope, v.Path) || pathfold.MatchAny(exclusions, v.Path, false) ||
			pathfold.MatchAny(exclusions, v.Path, true) || pathfold.MatchAny(exclusions, pathfold.NormalizeAliases(v.Path), true) {
			return false
		}
		for _, entry := range []domain.LandingTreeEntry{v.Before, v.After} {
			if entry != (domain.LandingTreeEntry{}) && ((entry.Mode != "100644" && entry.Mode != "100755") || !pathfold.ValidSHA1Hex(entry.Object)) {
				return false
			}
		}
		last = v.Path
	}
	return true
}

type AutomationEnrollment struct {
	Holder                    domain.AutomationHolder
	Guidance                  *skillguidance.Policy
	Evaluator, Build, Ceiling domain.Digest
	Bounds                    domain.AutomationBounds
	Grants                    []domain.AutomationGrantID
}

func (e AutomationEnrollment) GuidanceFor(release domain.AutomationSnapshot) (skillguidance.Policy, error) {
	id, err := domain.AutomationDigest(release)
	if err != nil {
		return skillguidance.Policy{}, err
	}
	p := *e.Guidance
	p.Holder, p.Release = e.Holder, id
	return p, nil
}

func (e AutomationEnrollment) CapabilityDigest() (domain.Digest, error) {
	var channel *domain.AutomationSource
	if e.Guidance != nil {
		p := *e.Guidance
		p.Holder = e.Holder
		source := p.Channel()
		channel = &source
	}
	return domain.AutomationDigest(struct {
		Channel                                    *domain.AutomationSource
		Evaluator, Ceiling, Policy, Profile, Trust domain.Digest
	}{channel, e.Evaluator, e.Ceiling, e.Bounds.Policy, e.Bounds.Profile, e.Bounds.Trust})
}

func (e AutomationEnrollment) Admits(release domain.AutomationSnapshot) bool {
	capabilities, err := e.CapabilityDigest()
	return err == nil && contentaddr.Valid(string(e.Ceiling)) && capabilities == release.Capabilities && release.Validate() == nil &&
		release.Matches(domain.AutomationControl{Designation: e.Holder}) && e.Build == release.Build && e.Evaluator == release.Evaluator &&
		e.Bounds.Lineage == release.Lineage && e.Bounds.Capabilities == release.Capabilities && slices.Equal(e.Grants, release.Grants) &&
		contentaddr.Valid(string(e.Bounds.Policy))
}

func (e AutomationEnrollment) Covers(p, release domain.AutomationSnapshot) bool {
	var source domain.AutomationSource
	if e.Guidance != nil {
		policy, err := e.GuidanceFor(release)
		if err != nil {
			return false
		}
		if source, err = policy.Source(); err != nil {
			return false
		}
	}
	if p.Guidance != nil && p.Guidance.Source != source {
		return false
	}
	p.Guidance, p.Revision = nil, release.Revision
	return e.Admits(release) && reflect.DeepEqual(p, release)
}
