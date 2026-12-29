package engine

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestLandingAmbiguousRepair(t *testing.T) {
	t.Parallel()
	api := publish.LandingRename{Path: "api.go", Before: "package p\nfunc Old(i int) int {return i}", After: "package p\nfunc New(i int) int {return i}"}
	use := publish.LandingRename{Path: "use.go", Before: "package p\nvar v = Old(1)", After: "package p\nvar v = New(1)"}
	use.Path = "use_test.go"
	external := use
	external.After = "package p_test\nvar v = Old(2)"
	if _, ok := landedRename([]publish.LandingRename{api, use}, []publish.LandingRename{external}); ok {
		t.Fatal("rewrote a call in a different package")
	}
	for _, tc := range []struct{ name, extra, edit string }{
		{"two replacements", "; func Other(i int) int {return i}", "var v = Old(2)"},
		{"drift", " ", "var v = Old(2)"},
		{"unrelated string", "", "var v = Old(2); const s = \"Old\""},
		{"shadow", "", "func f(Old func(int)) { Old(2) }"},
		{"selector", "", "var v = x.Old(2)"},
	} {
		landed := []publish.LandingRename{api, use}
		landed[0].After += tc.extra
		approved := use
		approved.After = "package p\n" + tc.edit
		if _, ok := landedRename(landed, []publish.LandingRename{approved}); ok {
			t.Errorf("accepted %s", tc.name)
		}
	}
}

func TestLandingAudit(t *testing.T) {
	t.Parallel()
	change := domain.LandingTreeChange{Path: "src/api.go", After: domain.LandingTreeEntry{Mode: "100644", Object: strings.Repeat("a", 40)}}
	delta := []domain.LandingTreeChange{change}
	scope := []string{"src/**"}
	controls := []string{"src/controls/**"}
	replay := publish.LandingReplay{Before: delta, Changes: delta, Commits: []publish.LandingCommit{{Before: delta, Changes: delta}}}
	if !AuditLanding(replay, delta, controls, scope, scope) || AuditLanding(replay, delta, controls, nil, scope) || AuditLanding(replay, delta, controls, scope, nil) {
		t.Fatal("scope not enforced")
	}
	for _, field := range []string{"mode", "object", "path", "transient control"} {
		bad := change
		switch field {
		case "mode":
			bad.After.Mode = "100755"
		case "object":
			bad.After.Object = strings.Repeat("b", 40)
		case "path":
			bad.Path = "src/other.go"
		case "transient control":
			bad.Path = "src/controls/advisory"
		}
		modified := replay
		modified.Changes = []domain.LandingTreeChange{bad}
		if field == "transient control" {
			modified.Changes = delta
			modified.Commits = []publish.LandingCommit{{Before: []domain.LandingTreeChange{bad}, Changes: []domain.LandingTreeChange{bad}}, replay.Commits[0]}
		}
		if AuditLanding(modified, delta, controls, scope, scope) {
			t.Errorf("accepted %s", field)
		}
	}
}
