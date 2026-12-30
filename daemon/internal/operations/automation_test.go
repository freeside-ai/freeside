package operations_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestAutomationPreflightSeparatesOperationRights(t *testing.T) {
	t.Parallel()
	h := domain.AutomationHolder{Scope: domain.AutomationScope{Project: "p", RepositoryID: 1, Role: domain.LandApprovedPRs}, OwnerID: 2, AppID: 3, BotID: 4, AppInstallationID: 5, Generation: 1, Operator: "owner", Installation: "host"}
	p := publish.AutomationProbe{
		RepositoryID: 1, OwnerID: 2, AppID: 3, BotID: 4, InstallationID: 5,
		Permissions: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write"},
		Strict:      true, NoBypass: true, RaceAccepted: true, TargetOnly: true, Target: "main",
	}
	denied := func(name string) bool {
		t.Helper()
		for _, c := range operations.AutomationPreflight(h, "main", p) {
			if c.Operation == name {
				return len(c.Denied) > 0
			}
		}
		t.Fatalf("missing %s", name)
		return true
	}
	if denied(string(domain.MergePR)) || !denied(string(domain.RetryCI)) {
		t.Fatal("CI rights conflated with merge")
	}
	p.Target = "release"
	if !denied(string(domain.MergePR)) {
		t.Fatal("same-head retarget allowed")
	}
	h.Scope.Role = domain.MergeCleanup
	if denied(string(domain.EditTracker)) || denied(string(domain.RetargetPR)) || !denied(string(domain.RemoveBranch)) {
		t.Fatal("unavailable branch lease blocked independent tracker or child cleanup")
	}
	p.Permissions["pull_requests"] = "read"
	if !denied(string(domain.RetargetPR)) || denied(string(domain.EditTracker)) {
		t.Fatal("child retarget accepted without pull request write")
	}
}
