package engine_test

import (
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAutomationHandoverRequiresOneDrainedRole(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	h := domain.AutomationHolder{Scope: domain.AutomationScope{Project: "p", RepositoryID: 1, Role: domain.MergeCleanup}, OwnerID: 1, AppID: 2, BotID: 3, AppInstallationID: 4, Operator: "operator", Installation: "mac", Generation: 2}
	tip := strings.Repeat("a", 40)
	b := engine.AutomationAssignment{Generation: 2, Landing: "freeside", Cleanup: "freeside"}
	release := engine.AutomationRelease{Role: domain.MergeCleanup, PR: 6, Merged: true, MergeCommit: strings.Repeat("b", 40), Head: tip, LiveHead: tip, Generation: 2, To: "freeside"}
	id, err := engine.AutomationEpisode(h.Scope.RepositoryID, release.Role, release.PR, release.MergeCommit)
	if err != nil {
		t.Fatal(err)
	}
	v := engine.AutomationHandover{
		Previous: engine.AutomationAssignment{Generation: 1, Landing: "freeside", Cleanup: "standalone"}, Current: b, Next: h, LanderRead: b, CleanupRead: b,
		Blob: tip, RemoteBlob: tip, Cutoff: now, ReplayFrom: now.Unix() - 60, InventoryComplete: true, Excluded: true, CredentialsRetired: true, Drained: true, Reconciled: true, RetainedVerified: true, TransfersComplete: true,
		Installations: []engine.AutomationInstall{{Machine: "host", Lander: 1, Fixer: 1, Cleanup: 1, LockAbsent: true, Stopped: true, Pending: []int{6}}},
		Confirmed:     []domain.Digest{}, PendingApprovals: []domain.Digest{}, HandBacks: []domain.Digest{}, UnfinishedCleanup: []domain.Digest{id}, Releases: []engine.AutomationRelease{release},
	}
	if _, err := v.Transfer(now); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*engine.AutomationHandover){
		func(x *engine.AutomationHandover) { x.Previous.Landing = "standalone" },
		func(x *engine.AutomationHandover) { x.ReplayFrom = 0 },
		func(x *engine.AutomationHandover) { x.Excluded = false },
		func(x *engine.AutomationHandover) { x.CredentialsRetired = false },
		func(x *engine.AutomationHandover) { x.Previous.Generation = 2 },
		func(x *engine.AutomationHandover) { x.RetainedVerified = false },
		func(x *engine.AutomationHandover) { x.Releases = nil },
		func(x *engine.AutomationHandover) {
			r := release
			r.Generation--
			x.Releases = []engine.AutomationRelease{r}
		},
		func(x *engine.AutomationHandover) {
			r := release
			r.Merged = false
			x.Releases = []engine.AutomationRelease{r}
		},
		func(x *engine.AutomationHandover) {
			i := v.Installations[0]
			i.Fixer = 0
			x.Installations = []engine.AutomationInstall{i}
		},
	} {
		x := v
		change(&x)
		if _, err := x.Transfer(now); err == nil {
			t.Fatal("accepted incomplete handover")
		}
	}
}

func TestAutomationExcludesBothTreesUnderAdvisoryPolicy(t *testing.T) {
	t.Parallel()
	profile := domain.AutomationTrustProfile{CandidateAutomationChanges: domain.AutomationChangesAdvisory, ProtectedPaths: domain.ProtectedPathConfig{ExtraAutomationControlPatterns: []string{"project/authority"}}}
	paths := store.LandingExclusions(profile, engine.AutomationControlPaths)
	file := domain.LandingTreeEntry{Mode: "100644", Object: strings.Repeat("a", 40)}
	clean := []domain.LandingTreeChange{{Path: "src/after", After: file}}
	scope := []string{"**"}
	changes := engine.AutomationChanges{Complete: true, Proposed: clean, Integrated: clean}
	if !changes.Permitted(paths, scope) {
		t.Fatal("denied ordinary file")
	}
	for _, path := range []string{".github/workflows/ci.yml", ".GiThUb/WORKFLOWS/job", "src/AGENTS.md", "docs/plan.md", "project/authority", "scripts/release"} {
		rename := []domain.LandingTreeChange{{Path: path, Before: file}, {Path: "src/after", After: file}}
		for _, v := range []engine.AutomationChanges{{Complete: true, Proposed: rename, Integrated: clean}, {Complete: true, Proposed: clean, Integrated: rename}} {
			if v.Permitted(paths, scope) {
				t.Fatal("allowed protected rename", path)
			}
		}
	}
	changes.Complete = false
	if changes.Permitted(paths, scope) {
		t.Fatal("accepted incomplete evidence")
	}
}
