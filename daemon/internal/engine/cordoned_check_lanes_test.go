package engine

import (
	"errors"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	checkedCommand  = `{"argv":["/usr/bin/true"],"room":"macos_host"}`
	docsCommand     = `{"argv":["/usr/bin/docs"],"room":"macos_host","paths":["docs/"]}`
	imageCommand    = `{"argv":["/usr/bin/true"],"room":"project_image"}`
	sourceChangedIn = "src/main.go"
)

func laneRecipe(commands string) []byte {
	return []byte(`{"commands":[` + commands + `],"capture":"none"}`)
}

func (c checkCandidate) laneRooms(t *testing.T, mode domain.ExecutionMode, commands string) verificationRoomSet {
	t.Helper()
	set, err := c.w.verificationRooms(t.Context(), c.task, productionBinding{movedMode: mode}, hostRoomForTest{},
		laneRecipe(commands), []importer.Change{{Path: sourceChangedIn, Kind: importer.ChangeModified}}, "candidate-sha")
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestAVerificationAsksForASecondPlaceOnlyWhenTwoChecksCanShareIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode     domain.ExecutionMode
		commands string
		want     int
	}{
		"two checked commands":     {domain.ExecutionModeCordoned, checkedCommand + "," + imageCommand, 2},
		"one left by the changes":  {domain.ExecutionModeCordoned, docsCommand + "," + checkedCommand, 1},
		"one command":              {domain.ExecutionModeCordoned, checkedCommand, 1},
		"another runs in the ward": {"", checkedCommand + "," + checkedCommand + "," + imageCommand, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCordonedCandidate(t, "studio")
			set := c.laneRooms(t, tc.mode, tc.commands)
			room, ok := set.rooms[verify.ClassMacOSHost].(*cordonedCheckRoom)
			if !ok || room.Lanes() != tc.want {
				t.Fatalf("room = %+v, want %d lanes", set.rooms[verify.ClassMacOSHost], tc.want)
			}
			if held := c.held(t); held == nil || held.Places != tc.want {
				t.Fatalf("held = %+v, want %d places", held, tc.want)
			}
		})
	}
}

func TestTwoCheckLanesSettleOnceAndKeepBothPlacesUntilEveryEndIsProven(t *testing.T) {
	t.Parallel()
	c := newCordonedCandidate(t, "studio")
	port := c.ports["studio"]
	port.inFlight, port.finish = make(chan string), make(chan struct{})
	set := c.laneRooms(t, domain.ExecutionModeCordoned, checkedCommand+","+docsCommand+","+checkedCommand)
	room := set.rooms[verify.ClassMacOSHost].(*cordonedCheckRoom)
	invocation := c.task.verificationInvocationID()
	ids := []string{cordonedCheckRunID(invocation, 0), cordonedCheckRunID(invocation, 1), cordonedCheckRunID(invocation, 2)}
	port.ends = map[string]CordonedCheckEnd{ids[2]: {EndedBy: stage.CordonEndedByExited}}

	if err := room.Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := room.Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for _, ordinal := range []int{0, 2} {
		go func() {
			_, err := room.RunCommand(t.Context(), ordinal, "/work", []string{"/usr/bin/true"})
			done <- err
		}()
	}
	started := []string{<-port.inFlight, <-port.inFlight}
	slices.Sort(started)
	if want := []string{ids[0], ids[2]}; !slices.Equal(started, want) {
		t.Fatalf("in flight %v, want each command under its own ordinal's run %v", started, want)
	}
	port.mu.Lock()
	events := slices.Clone(port.events)
	port.mu.Unlock()
	if want := []string{
		"recover " + ids[0], "recover " + ids[0] + "-base",
		"recover " + ids[1], "recover " + ids[1] + "-base",
		"recover " + ids[2], "release " + ids[2], "recover " + ids[2] + "-base",
	}; !slices.Equal(events, want) {
		t.Fatalf("before either check ran: %v, want every earlier run settled once: %v", events, want)
	}
	close(port.finish)
	if err := errors.Join(<-done, <-done); err != nil {
		t.Fatal(err)
	}

	port.mu.Lock()
	port.unproven = map[string]bool{ids[2]: true}
	port.mu.Unlock()
	if err := c.w.releaseCordonedChecks(t.Context(), *set.checks); err != nil {
		t.Fatal(err)
	}
	if held := c.held(t); held == nil || held.Places != 2 {
		t.Fatalf("held = %+v with one check's end unproven, want both places kept", held)
	}
	port.mu.Lock()
	port.unproven = nil
	port.mu.Unlock()
	if err := c.w.releaseCordonedChecks(t.Context(), *set.checks); err != nil {
		t.Fatal(err)
	}
	if held := c.held(t); held != nil {
		t.Fatalf("held = %+v once every end is proven, want both places free", held)
	}
}

func TestNeitherLaneStartsWhenAnEarlierCheckCannotBeSettled(t *testing.T) {
	t.Parallel()
	c := newCordonedCandidate(t, "studio")
	port := c.ports["studio"]
	set := c.laneRooms(t, domain.ExecutionModeCordoned, checkedCommand+","+checkedCommand)
	room := set.rooms[verify.ClassMacOSHost].(*cordonedCheckRoom)
	port.unproven = map[string]bool{cordonedCheckRunID(c.task.verificationInvocationID(), 1): true}
	if err := room.Settle(t.Context()); !errors.Is(err, stage.ErrCordonEndUnproven) {
		t.Fatalf("settling a run left unproven = %v, want ErrCordonEndUnproven", err)
	}
	for ordinal := range 2 {
		if _, err := room.RunCommand(t.Context(), ordinal, "/work", []string{"/usr/bin/true"}); !errors.Is(err, verify.ErrInvalidOptions) {
			t.Fatalf("command %d beside a run left unproven = %v, want a refusal", ordinal, err)
		}
	}
	if checks, recovered, _ := port.snapshot(); len(checks) != 0 || len(recovered) != 3 {
		t.Fatalf("started %v after %d recoveries, want none after one pass that stops at the unproven run", checks, len(recovered))
	}
}

func TestTwoCheckLanesFallBackToOnePlaceWhenHostHasOnlyOneAvailable(t *testing.T) {
	t.Parallel()
	c := newCordonedCandidate(t, "studio")
	one := 1
	if err := c.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCordonedCountOverride(t.Context(), "studio", &one)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	set := c.laneRooms(t, domain.ExecutionModeCordoned, checkedCommand+","+imageCommand)
	room, ok := set.rooms[verify.ClassMacOSHost].(*cordonedCheckRoom)
	if !ok || room.Lanes() != 1 {
		t.Fatalf("room = %+v, want 1 lane", set.rooms[verify.ClassMacOSHost])
	}
	if held := c.held(t); held == nil || held.Places != 1 {
		t.Fatalf("held = %+v, want 1 place", held)
	}
	if err := c.w.releaseCordonedChecks(t.Context(), *set.checks); err != nil {
		t.Fatal(err)
	}
	if held := c.held(t); held != nil {
		t.Fatalf("held = %+v after release, want nil", held)
	}
}
