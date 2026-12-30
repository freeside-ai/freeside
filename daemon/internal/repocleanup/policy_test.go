package repocleanup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func fixture(t *testing.T, name string) ([]byte, Policy) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name+".json")) //nolint:gosec // G304: test-owned fixture path under testdata
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(raw, domain.Digest(contentaddr.Sum(raw)))
	if err != nil {
		t.Fatal(name, err)
	}
	return raw, p
}

func TestPolicyBoundsEffects(t *testing.T) {
	t.Parallel()
	_, freeside := fixture(t, "freeside")
	_, plain := fixture(t, "no-trackers")
	branch := func(name string) domain.AutomationEffect {
		ref := "refs/heads/" + name
		return domain.AutomationEffect{Action: domain.RemoveBranch, Branch: &ref}
	}
	for _, c := range []struct {
		name     string
		effect   domain.AutomationEffect
		freeside bool
		plain    bool
	}{
		{"tracker", domain.AutomationEffect{Action: domain.EditTracker}, true, false},
		{"child", domain.AutomationEffect{Action: domain.RetargetPR}, true, true},
		{"merged branch", branch("feat/x"), true, true},
		{"kept branch", branch("main"), false, false},
		{"release branch", branch("release/1"), true, false},
		{"checkout", domain.AutomationEffect{Action: domain.RemoveCheckout}, false, false},
		{"merge", domain.AutomationEffect{Action: domain.MergePR}, false, false},
	} {
		if freeside.Permits(c.effect) != c.freeside || plain.Permits(c.effect) != c.plain {
			t.Error(c.name)
		}
	}
	if freeside.Idle() || plain.Idle() {
		t.Fatal("working policy is idle")
	}
}

func TestPolicyRefusesAlteredText(t *testing.T) {
	t.Parallel()
	raw, _ := fixture(t, "freeside")
	other, _ := fixture(t, "no-trackers")
	if _, err := Parse(raw, domain.Digest(contentaddr.Sum(other))); err == nil {
		t.Fatal("accepted another policy's digest")
	}
	for _, change := range [][2]string{
		{`"version": 1`, `"version": 2`},
		{`"version": 1,`, `"version": 1, "allow_all": true,`},
		{`"retarget_children": true,`, ``},
		{`{"label": "tracker"}`, `{"label": ""}`},
		{`{"label": "tracker"}`, `{"label": "a,b"}`},
		{`["main"]`, `null`},
		{`["main"]`, `["["]`},
		{`["main"]`, `["refs/heads/main"]`},
		{`72`, `0`},
		{`72`, `1000000`},
	} {
		text := strings.Replace(string(raw), change[0], change[1], 1)
		if text == string(raw) {
			t.Fatal(change)
		}
		if _, err := Parse([]byte(text), domain.Digest(contentaddr.Sum([]byte(text)))); err == nil {
			t.Error("accepted", change[1])
		}
	}
}
