package verify

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/importer"
)

const fourCommandRecipe = `{"commands": [["go", "0"], ["go", "1"], ["go", "2"], ["go", "3"]], "capture": "none"}`

type laneEnd struct {
	exit int
	err  error
}

type laneRoom struct {
	lanes    int
	leftRuns func(context.Context) error

	mu         sync.Mutex
	running    map[int]bool
	peak       int
	started    []int
	deadlines  map[int]time.Time
	canceled   []int
	workspaces map[string]bool
	starts     chan int
	ends       [4]chan laneEnd
}

func newLaneRoom(lanes int) *laneRoom {
	r := &laneRoom{lanes: lanes, running: map[int]bool{}, workspaces: map[string]bool{}, deadlines: map[int]time.Time{}, starts: make(chan int, 4)}
	for i := range r.ends {
		r.ends[i] = make(chan laneEnd)
	}
	return r
}

func newSerialRoom(ends map[int]laneEnd) *laneRoom {
	r := newLaneRoom(1)
	for ordinal, end := range ends {
		r.ends[ordinal] = make(chan laneEnd, 1)
		r.ends[ordinal] <- end
	}
	return r
}

func (r *laneRoom) Placement() Placement { return cordonedOnDaemonHost }

func (r *laneRoom) Lanes() int { return r.lanes }

func (r *laneRoom) Settle(ctx context.Context) error {
	if r.leftRuns == nil {
		return nil
	}
	left := r.leftRuns
	r.leftRuns = nil
	return left(ctx)
}

func (r *laneRoom) Run(ctx context.Context, workdir string, argv []string) (StepResult, error) {
	ordinal, err := strconv.Atoi(argv[1])
	if err != nil {
		return StepResult{}, err
	}
	return r.RunCommand(ctx, ordinal, workdir, argv)
}

func (r *laneRoom) RunCommand(ctx context.Context, ordinal int, workdir string, argv []string) (StepResult, error) {
	if argv[1] != strconv.Itoa(ordinal) {
		return StepResult{}, fmt.Errorf("command %v ran under ordinal %d", argv, ordinal)
	}
	marker := filepath.Join(workdir, "ran")
	if _, err := os.Stat(marker); err == nil {
		return StepResult{}, fmt.Errorf("command %d got a used workspace", ordinal)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return StepResult{}, err
	}
	r.mu.Lock()
	r.started = append(r.started, ordinal)
	r.deadlines[ordinal], _ = ctx.Deadline()
	r.workspaces[workdir] = true
	r.running[ordinal] = true
	r.peak = max(r.peak, len(r.running))
	r.mu.Unlock()
	r.starts <- ordinal
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.running, ordinal)
	}()
	select {
	case end := <-r.ends[ordinal]:
		return StepResult{ExitCode: end.exit, Output: fmt.Appendf(nil, "output of %d\n", ordinal)}, end.err
	case <-ctx.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		r.canceled = append(r.canceled, ordinal)
		return StepResult{}, ctx.Err()
	}
}

func (r *laneRoom) inFlight() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.running))
}

func (r *laneRoom) awaitStarts(t *testing.T, want ...int) {
	t.Helper()
	got := make([]int, len(want))
	for i := range got {
		got[i] = <-r.starts
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("started %v, want %v", got, want)
	}
}

type verification struct {
	result Result
	err    error
}

func laneFixture(t *testing.T, changes []importer.Change, recipe string) (string, Options) {
	t.Helper()
	checkout, opts, _ := verifyFixture(t, map[string]string{"main.go": "package main\n"}, changes)
	opts.RecipeSource = ConfigRecipe([]byte(recipe))
	opts.Now = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return checkout, opts
}

func verifySerially(t *testing.T, checkout string, opts Options, ends map[int]laneEnd) verification {
	t.Helper()
	room := newSerialRoom(ends)
	opts.Rooms = imageRooms(room)
	result, err := Verify(t.Context(), checkout, opts)
	if room.peak != 1 {
		t.Fatalf("the serial run had %d commands in flight, want 1: %v", room.peak, err)
	}
	return verification{result: result, err: err}
}

func verifyInLanes(ctx context.Context, checkout string, opts Options) <-chan verification {
	done := make(chan verification, 1)
	go func() {
		result, err := Verify(ctx, checkout, opts)
		done <- verification{result: result, err: err}
	}()
	return done
}

func requireSame(t *testing.T, got, want verification) {
	t.Helper()
	if fmt.Sprint(got.err) != fmt.Sprint(want.err) {
		t.Fatalf("two lanes ended %v, the serial run %v", got.err, want.err)
	}
	if !reflect.DeepEqual(got.result, want.result) {
		t.Fatalf("two lanes gave\n%+v\nthe serial run\n%+v", got.result, want.result)
	}
}

func TestTwoLanesRunTwoCommandsAtOnceInRecipeOrder(t *testing.T) {
	t.Parallel()
	checkout, opts := laneFixture(t, nil, fourCommandRecipe)
	want := verifySerially(t, checkout, opts, map[int]laneEnd{0: {}, 1: {}, 2: {}, 3: {}})
	room := newLaneRoom(2)
	opts.Rooms = imageRooms(room)
	var begun []int
	opts.Progress = func(p StepProgress) { begun = append(begun, p.Ordinal) }
	done := verifyInLanes(t.Context(), checkout, opts)
	for _, step := range []struct {
		starts, inFlight []int
		finish           int
	}{
		{[]int{0, 1}, []int{0, 1}, 1}, {[]int{2}, []int{0, 2}, 0}, {[]int{3}, []int{2, 3}, 2}, {nil, nil, 3},
	} {
		room.awaitStarts(t, step.starts...)
		if got := room.inFlight(); step.inFlight != nil && !slices.Equal(got, step.inFlight) {
			t.Fatalf("in flight %v, want %v", got, step.inFlight)
		}
		room.ends[step.finish] <- laneEnd{}
	}
	requireSame(t, <-done, want)
	if room.peak != 2 || !slices.Equal(begun, []int{0, 1, 2, 3}) || len(room.workspaces) != 4 {
		t.Fatalf("peak %d, begun %v, %d workspaces; want 2, recipe order, and one workspace each",
			room.peak, begun, len(room.workspaces))
	}
}

func TestOneLaneUnlessOneRoomAllowsTwo(t *testing.T) {
	t.Parallel()
	twoRooms := `{"commands": [["go", "0"], {"argv": ["go", "1"], "room": "macos_host"}, ["go", "2"], ["go", "3"]], "capture": "none"}`
	for name, tc := range map[string]struct {
		recipe string
		lanes  int
		rooms  func(room *laneRoom) map[ExecutionClass]Room
	}{
		"one lane allowed": {fourCommandRecipe, 1, func(room *laneRoom) map[ExecutionClass]Room {
			return imageRooms(room)
		}},
		"no lanes interface": {fourCommandRecipe, 2, func(room *laneRoom) map[ExecutionClass]Room {
			return imageRooms(struct{ PlacedRoom }{room})
		}},
		"two rooms": {twoRooms, 2, func(room *laneRoom) map[ExecutionClass]Room {
			return map[ExecutionClass]Room{ClassProjectImage: room, ClassMacOSHost: struct{ PlacedRoom }{room}}
		}},
		"two laned rooms": {twoRooms, 2, func(room *laneRoom) map[ExecutionClass]Room {
			return map[ExecutionClass]Room{ClassProjectImage: room, ClassMacOSHost: &struct{ LanedRoom }{room}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkout, opts := laneFixture(t, nil, tc.recipe)
			room := newLaneRoom(tc.lanes)
			opts.Rooms = tc.rooms(room)
			done := verifyInLanes(t.Context(), checkout, opts)
			for ordinal := range 4 {
				room.awaitStarts(t, ordinal)
				room.ends[ordinal] <- laneEnd{}
			}
			if got := <-done; got.err != nil || got.result.Outcome != OutcomePassed || room.peak != 1 {
				t.Fatalf("verification = %+v with %d in flight, want a pass one command at a time", got, room.peak)
			}
		})
	}
}

func TestTwoLanesFailAsASerialRunDoes(t *testing.T) {
	t.Parallel()
	failed, broken := laneEnd{exit: 2}, laneEnd{err: errors.New("the room broke")}
	for name, tc := range map[string]struct {
		ends     map[int]laneEnd
		finish   []int
		then     []int
		canceled []int
	}{
		"the earlier fails":                        {map[int]laneEnd{0: failed}, []int{0}, nil, []int{1}},
		"the later fails":                          {map[int]laneEnd{0: {}, 1: failed}, []int{1, 0}, nil, nil},
		"the later fails, then the earlier":        {map[int]laneEnd{0: failed, 1: {exit: 3}}, []int{1, 0}, nil, nil},
		"the earlier breaks":                       {map[int]laneEnd{0: broken}, []int{0}, nil, []int{1}},
		"the later breaks":                         {map[int]laneEnd{0: {}, 1: broken}, []int{1, 0}, nil, nil},
		"the later breaks, then the earlier fails": {map[int]laneEnd{0: failed, 1: broken}, []int{1, 0}, nil, nil},
		"the later fails, then the earlier breaks": {map[int]laneEnd{0: broken, 1: failed}, []int{1, 0}, nil, nil},
		"a finished later command is dropped": {
			map[int]laneEnd{0: failed, 1: {}}, []int{1, 0}, []int{2}, []int{2},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkout, opts := laneFixture(t, nil, fourCommandRecipe)
			want := verifySerially(t, checkout, opts, tc.ends)
			room := newLaneRoom(2)
			opts.Rooms = imageRooms(room)
			done := verifyInLanes(t.Context(), checkout, opts)
			room.awaitStarts(t, 0, 1)
			for i, ordinal := range tc.finish {
				room.ends[ordinal] <- tc.ends[ordinal]
				if i == 0 {
					room.awaitStarts(t, tc.then...)
				}
			}
			requireSame(t, <-done, want)
			if got := room.inFlight(); len(got) != 0 || !slices.Equal(room.canceled, tc.canceled) {
				t.Fatalf("returned with %v in flight and %v canceled, want none and %v", got, room.canceled, tc.canceled)
			}
			if len(room.started) != 2+len(tc.then) {
				t.Fatalf("started %v, want no command after the failure", room.started)
			}
		})
	}
}

func TestTwoLanesReportDoesNotDependOnWhichFinishesFirst(t *testing.T) {
	t.Parallel()
	changes := []importer.Change{{Path: "main.go", Kind: importer.ChangeAdded, Mode: "100644", Digest: "sha256:bb"}}
	checkout, opts := laneFixture(t, changes,
		`{"commands": [["go", "0"], {"argv": ["go", "1"], "room": "project_image", "paths": ["docs/"]}, ["go", "2"], ["go", "3"]], "capture": "none"}`)
	want := verifySerially(t, checkout, opts, map[int]laneEnd{0: {}, 2: {}, 3: {}})
	if len(want.result.Steps) != 4 || want.result.Steps[1].NotApplicable == nil {
		t.Fatalf("serial steps = %+v, want the second skipped", want.result.Steps)
	}
	for _, finish := range [][]int{{0, 2, 3}, {2, 0, 3}, {2, 3, 0}} {
		room := newLaneRoom(2)
		opts.Rooms = imageRooms(room)
		done := verifyInLanes(t.Context(), checkout, opts)
		room.awaitStarts(t, 0, 2)
		room.ends[finish[0]] <- laneEnd{}
		room.awaitStarts(t, 3)
		for _, ordinal := range finish[1:] {
			room.ends[ordinal] <- laneEnd{}
		}
		requireSame(t, <-done, want)
	}
}

func TestCancelingAVerificationStopsBothLanes(t *testing.T) {
	t.Parallel()
	checkout, opts := laneFixture(t, nil, fourCommandRecipe)
	room := newLaneRoom(2)
	opts.Rooms = imageRooms(room)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := verifyInLanes(ctx, checkout, opts)
	room.awaitStarts(t, 0, 1)
	cancel()
	if got := <-done; !errors.Is(got.err, context.Canceled) {
		t.Fatalf("canceled verification = %v, want context.Canceled", got.err)
	}
	slices.Sort(room.canceled)
	if got := room.inFlight(); len(got) != 0 || !slices.Equal(room.canceled, []int{0, 1}) {
		t.Fatalf("in flight %v, canceled %v; want both stopped", got, room.canceled)
	}
}

func TestSettlingLeftRunsSpendsNoCommandsTime(t *testing.T) {
	t.Parallel()
	checkout, opts := laneFixture(t, nil, fourCommandRecipe)
	room := newLaneRoom(2)
	opts.Rooms = imageRooms(room)
	var settledAt time.Time
	room.leftRuns = func(context.Context) error {
		settledAt = time.Now()
		return nil
	}
	done := verifyInLanes(t.Context(), checkout, opts)
	room.awaitStarts(t, 0, 1)
	for ordinal, deadline := range room.deadlines {
		if deadline.Before(settledAt.Add(DefaultCommandTimeout)) {
			t.Fatalf("command %d's time began before the left runs were settled", ordinal)
		}
	}
	room.ends[0] <- laneEnd{exit: 1}
	if got := <-done; got.err != nil || got.result.Outcome != OutcomeFailed {
		t.Fatalf("verification = %+v", got)
	}
}

func TestNoCommandStartsWhenLeftRunsCannotBeSettled(t *testing.T) {
	t.Parallel()
	checkout, opts := laneFixture(t, nil, fourCommandRecipe)
	room := newLaneRoom(2)
	opts.Rooms = imageRooms(room)
	unproven := errors.New("a left run's end is unproven")
	room.leftRuns = func(context.Context) error { return unproven }
	if got := <-verifyInLanes(t.Context(), checkout, opts); !errors.Is(got.err, unproven) || len(room.started) != 0 {
		t.Fatalf("verification = %v after starting %v, want the settling error and no start", got.err, room.started)
	}
}
