package repocleanup

import (
	"testing"
	"time"
)

func merged() Merge {
	return Merge{PR: 7, Repository: 1, HeadRepository: 1, BaseRef: "refs/heads/main", HeadRef: "refs/heads/feat/a", Head: "a"}
}

func TestChildDecision(t *testing.T) {
	t.Parallel()
	_, p := fixture(t, "no-trackers")
	child := Pull{Number: 8, Open: true, HeadRepository: 1, BaseRef: "refs/heads/feat/a", HeadRef: "refs/heads/feat/b", Head: "b"}
	for _, c := range []struct {
		name string
		want State
		edit func(*Merge, *Pull, *Policy)
	}{
		{"retained", Kept, func(m *Merge, c *Pull, _ *Policy) {
			m.HeadRef, c.BaseRef = "refs/heads/release/1", "refs/heads/release/1"
		}},
		{"eligible", Ready, func(*Merge, *Pull, *Policy) {}},
		{"closed", Unneeded, func(_ *Merge, c *Pull, _ *Policy) { c.Open = false }},
		{"moved", Kept, func(_ *Merge, c *Pull, _ *Policy) { c.BaseRef = "refs/heads/other" }},
		{"fork child", Kept, func(_ *Merge, c *Pull, _ *Policy) { c.HeadRepository = 2 }},
		{"head is target", Kept, func(_ *Merge, c *Pull, _ *Policy) { c.HeadRef = "refs/heads/main" }},
		{"policy", Kept, func(_ *Merge, _ *Pull, p *Policy) { p.RetargetChildren = false }},
		{"fork parent", Unneeded, func(m *Merge, _ *Pull, _ *Policy) { m.HeadRepository = 2 }},
	} {
		m, pull, policy := merged(), child, p
		c.edit(&m, &pull, &policy)
		if got := policy.Child(m, Branch{Exists: true, Tip: "a"}, pull, []Pull{pull}); got.State != c.want || !got.Valid() {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	for b, want := range map[Branch]State{
		{}:                                      Ready,
		{Exists: true, Tip: "b"}:                Kept,
		{Exists: true, Tip: "a", Default: true}: Kept,
		{Exists: true, Tip: "a", Protected: true}: Kept,
	} {
		if got := p.Child(merged(), b, child, nil); got.State != want {
			t.Errorf("%+v: %+v", b, got)
		}
	}
	twin := child
	twin.Number, twin.BaseRef = 9, "refs/heads/main"
	if got := p.Child(merged(), Branch{}, child, []Pull{child, twin}); got.State != Kept {
		t.Error("retargeted onto another pull request's branches", got)
	}
}

func TestBranchDecision(t *testing.T) {
	t.Parallel()
	_, p := fixture(t, "no-trackers")
	for _, c := range []struct {
		name        string
		want        State
		ref         string
		branch      Branch
		users       []int
		retargeting bool
		fork        bool
	}{
		{name: "removable", want: Ready, branch: Branch{Exists: true, Tip: "a"}},
		{name: "moved", want: Kept, branch: Branch{Exists: true, Tip: "b"}},
		{name: "protected", want: Kept, branch: Branch{Exists: true, Tip: "a", Protected: true}},
		{name: "default", want: Kept, branch: Branch{Exists: true, Tip: "a", Default: true}},
		{name: "retained", want: Kept, ref: "refs/heads/release/1", branch: Branch{Exists: true, Tip: "a"}},
		{name: "absent", want: Unneeded},
		{name: "used", want: Kept, branch: Branch{Exists: true, Tip: "a"}, users: []int{9}},
		{name: "retargeting", want: Waiting, branch: Branch{Exists: true, Tip: "a"}, users: []int{8}, retargeting: true},
		{name: "fork", want: Unneeded, branch: Branch{Exists: true, Tip: "a"}, fork: true},
	} {
		m := merged()
		if c.ref != "" {
			m.HeadRef = c.ref
		}
		if c.fork {
			m.HeadRepository = 2
		}
		if got := p.Branch(m, c.branch, c.users, c.retargeting); got.State != c.want || !got.Valid() {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

func TestClosingEvidenceWaitsThenHolds(t *testing.T) {
	t.Parallel()
	_, p := fixture(t, "freeside")
	since := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		closure     Closure
		early, late State
	}{{Completed, Ready, Ready}, {StillOpen, Waiting, Held}, {Dropped, Waiting, Held}, {Unproven, Waiting, Held}, {"other", Held, Held}} {
		d := Closing(17, c.closure)
		if got := p.Expire(d, since, since.Add(71*time.Hour)); got.State != c.early || !got.Valid() {
			t.Errorf("%s early: %+v", c.closure, got)
		}
		if got := p.Expire(d, since, since.Add(72*time.Hour)); got.State != c.late || !got.Valid() {
			t.Errorf("%s late: %+v", c.closure, got)
		}
	}
	for _, c := range AllChoices {
		if d := Judged(17, c); d.State == Ready || !d.Valid() {
			t.Errorf("judgment %s permitted work", c)
		}
	}
	if d := Judged(17, "merge"); d.State != Held {
		t.Error("unknown choice", d)
	}
}
