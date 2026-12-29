package publish

import (
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestHandBackPairedSwap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	approval := domain.AutomationEvent{ID: "approve", At: now, Approval: &domain.AutomationLabelEvent{ActorID: 9}}
	id, err := domain.AutomationDigest(approval)
	if err != nil {
		t.Fatal(err)
	}
	event := func(key, label string, actor int64, add bool, seconds int) timelineChange {
		v := timelineChange{ID: key, CreatedAt: now.Add(time.Second * time.Duration(seconds)), Type: "UnlabeledEvent"}
		if add {
			v.Type = "LabeledEvent"
		}
		v.Actor.DatabaseID = actor
		v.Actor.Login = "writer"
		v.Label.Name = label
		return v
	}
	first := event("approve", "approved", 9, true, 0)
	paired := event("clear", reworkLabel, 9, false, 0)
	for _, events := range [][]timelineChange{{paired, first}, {first, paired}} {
		if approvalLogin(events, approval, true) != "writer" || approvalLogin(events, approval, false) != "writer" {
			t.Fatal("paired restoration lost approval")
		}
	}
	for _, later := range []timelineChange{
		event("other", reworkLabel, 8, false, 0),
		event("late", reworkLabel, 9, false, 61),
		event("again", "approved", 9, true, 0),
		event("withdraw", "approved", 9, false, 0),
	} {
		if approvalLogin([]timelineChange{first, later}, approval, true) != "" {
			t.Fatal("ignored later intent")
		}
	}
	removed := event("remove", "approved", 4, false, 100)
	marked := event("rework", reworkLabel, 4, true, 100)
	retired := event("gone", reworkLabel, 9, false, 101)
	replaced := event("replacement", reworkLabel, 9, true, 102)
	if done, err := reworkRetired([]timelineChange{marked, retired, replaced}, marked.ID, true); err != nil || !done {
		t.Fatalf("replacement left the original removal pending: %v", err)
	}
	if _, err := reworkRetired([]timelineChange{replaced}, marked.ID, true); err == nil {
		t.Fatal("missing original proved removal")
	}
	for _, seconds := range []int{-120, -61, -60, 0, 60, 61, 120} {
		v := marked
		v.CreatedAt = v.CreatedAt.Add(time.Duration(seconds) * time.Second)
		events := []timelineChange{first, removed, v, event("other", "bug", 7, true, 250)}
		slices.SortStableFunc(events, func(a, b timelineChange) int { return a.CreatedAt.Compare(b.CreatedAt) })
		_, _, err := pairedSwap(events, approval, 4, id)
		if (err == nil) != (seconds >= -60 && seconds <= 60) {
			t.Fatalf("gap %d: %v", seconds, err)
		}
	}
	for name, events := range map[string][]timelineChange{
		"partial":           {first, removed},
		"other writer":      {first, event("remove", "approved", 8, false, 100), marked},
		"intervening":       {first, removed, event("again", "approved", 9, true, 100), marked},
		"undo":              {first, event("undo", reworkLabel, 9, false, 1), removed, marked},
		"later removal":     {first, removed, marked, event("gone", reworkLabel, 4, false, 101)},
		"replaced approval": {event("different", "approved", 9, true, 0), removed, marked},
	} {
		if _, _, err := pairedSwap(events, approval, 4, id); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
