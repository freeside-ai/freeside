package verify

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

type baseRun struct {
	ordinal int
	baseSHA string
	argv    []string
	files   map[string]bool
	beside  []int
}

type comparingRoom struct {
	*laneRoom
	base func(context.Context) (StepResult, error)
	runs []baseRun
}

func (r *comparingRoom) RunBaseCommand(
	ctx context.Context, ordinal int, baseSHA, workdir string, argv []string,
) (StepResult, error) {
	run := baseRun{ordinal: ordinal, baseSHA: baseSHA, argv: argv, files: map[string]bool{}, beside: r.inFlight()}
	for _, name := range []string{"README.md", "main.go", "ran"} {
		_, err := os.Stat(filepath.Join(workdir, name))
		run.files[name] = err == nil
	}
	r.runs = append(r.runs, run)
	return r.base(ctx)
}

func baseExits(code int) func(context.Context) (StepResult, error) {
	return func(context.Context) (StepResult, error) { return StepResult{ExitCode: code}, nil }
}

func TestAFailedCommandRunsOnceMoreOnTheBaseAfterBothLanesEnd(t *testing.T) {
	t.Parallel()
	checkout, opts := laneFixture(t, nil, fourCommandRecipe)
	room := &comparingRoom{laneRoom: newLaneRoom(2), base: baseExits(0)}
	opts.Rooms = imageRooms(room)
	done := verifyInLanes(t.Context(), checkout, opts)
	room.awaitStarts(t, 0, 1)
	room.ends[0] <- laneEnd{exit: 2}
	got := <-done
	if got.err != nil || got.result.Outcome != OutcomeFailed {
		t.Fatalf("verification = %+v", got)
	}
	want := []baseRun{{
		ordinal: 0, baseSHA: opts.BaseSHA, argv: []string{"go", "0"},
		files: map[string]bool{"README.md": true, "main.go": false, "ran": false},
	}}
	if len(room.runs) == 1 && len(room.runs[0].beside) == 0 {
		room.runs[0].beside = nil
	}
	if !reflect.DeepEqual(room.runs, want) {
		t.Fatalf("base runs = %+v, want the failed command once on the base's tree with no lane running: %+v", room.runs, want)
	}
	comparison := got.result.BaseComparison
	if comparison == nil || comparison.Outcome != BaseOutcomePassed || comparison.BaseSHA != opts.BaseSHA ||
		comparison.Placement != cordonedOnDaemonHost || comparison.Command() != "go 0" {
		t.Fatalf("comparison = %+v", comparison)
	}
}

func TestABaseResultNeverChangesTheVerdictOrItsEvidence(t *testing.T) {
	t.Parallel()
	checkout, opts := laneFixture(t, nil, fourCommandRecipe)
	ends := map[int]laneEnd{0: {}, 1: {exit: 2}}
	want := verifySerially(t, checkout, opts, ends)
	if want.err != nil || want.result.Outcome != OutcomeFailed || want.result.BaseComparison != nil {
		t.Fatalf("a room that can't run a base command gave %+v", want)
	}
	for name, tc := range map[string]struct {
		base    func(context.Context) (StepResult, error)
		outcome BaseOutcome
		exit    int
		missing string
	}{
		"the base passes": {baseExits(0), BaseOutcomePassed, 0, ""},
		"the base fails":  {baseExits(7), BaseOutcomeFailed, 7, ""},
		"the base run can't start": {func(context.Context) (StepResult, error) {
			return StepResult{}, errors.New("no desktop session")
		}, BaseOutcomeMissing, 0, "no desktop session"},
		"the base run ends with no exit status": {baseExits(-1), BaseOutcomeMissing, 0, "without an exit status"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := opts
			room := &comparingRoom{laneRoom: newSerialRoom(ends), base: tc.base}
			opts.ScratchParent, opts.Rooms = t.TempDir(), imageRooms(room)
			result, err := Verify(t.Context(), checkout, opts)
			got := result.BaseComparison
			if err != nil || got == nil || got.Outcome != tc.outcome || got.ExitCode != tc.exit ||
				!strings.Contains(got.MissingReason, tc.missing) || (got.MissingReason == "") != (tc.missing == "") {
				t.Fatalf("comparison = %+v, %v; want %s", got, err, tc.outcome)
			}
			result.BaseComparison = nil
			requireSame(t, verification{result: result}, want)
		})
	}
}

func TestACommandThatEndedWithoutAnExitIsNotComparedWithTheBase(t *testing.T) {
	t.Parallel()
	checkout, opts := laneFixture(t, nil, fourCommandRecipe)
	room := &comparingRoom{laneRoom: newSerialRoom(map[int]laneEnd{0: {exit: -1}}), base: baseExits(0)}
	opts.Rooms = imageRooms(room)
	result, err := Verify(t.Context(), checkout, opts)
	if err != nil || result.Outcome != OutcomeFailed || result.BaseComparison != nil || len(room.runs) != 0 {
		t.Fatalf("result %+v, %v after base runs %+v; want a failure with no comparison", result, err, room.runs)
	}
}

func TestCancelingABaseRunEndsTheVerification(t *testing.T) {
	t.Parallel()
	checkout, opts := laneFixture(t, nil, fourCommandRecipe)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	room := &comparingRoom{laneRoom: newSerialRoom(map[int]laneEnd{0: {exit: 1}})}
	room.base = func(ctx context.Context) (StepResult, error) {
		cancel()
		<-ctx.Done()
		return StepResult{}, ctx.Err()
	}
	opts.Rooms = imageRooms(room)
	result, err := Verify(ctx, checkout, opts)
	if !errors.Is(err, context.Canceled) || result.Outcome != "" {
		t.Fatalf("verification canceled on the base = %+v, %v; want no verdict", result, err)
	}
}

func TestTwoLaneBaseComparisonPicksLowestDecidingFailureAfterDrain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends        map[int]laneEnd
		wantOrdinal int
		wantBase    bool
	}{
		"later fails first, then earlier fails": {
			ends:        map[int]laneEnd{0: {exit: 2}, 1: {exit: 3}},
			wantOrdinal: 0,
			wantBase:    true,
		},
		"later fails with positive exit, earlier ends without exit": {
			ends:     map[int]laneEnd{0: {exit: -1}, 1: {exit: 3}},
			wantBase: false,
		},
		"later fails first, earlier passes": {
			ends:        map[int]laneEnd{0: {}, 1: {exit: 2}},
			wantOrdinal: 1,
			wantBase:    true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkout, opts := laneFixture(t, nil, fourCommandRecipe)
			want := verifySerially(t, checkout, opts, tc.ends)
			room := &comparingRoom{laneRoom: newLaneRoom(2), base: baseExits(0)}
			opts.Rooms = imageRooms(room)
			done := verifyInLanes(t.Context(), checkout, opts)
			room.awaitStarts(t, 0, 1)
			room.ends[1] <- tc.ends[1]
			room.ends[0] <- tc.ends[0]
			got := <-done
			if got.err != nil || got.result.Outcome != OutcomeFailed {
				t.Fatalf("verification = %+v", got)
			}
			if !tc.wantBase {
				if got.result.BaseComparison != nil || len(room.runs) != 0 {
					t.Fatalf("base comparison = %+v after runs %+v, want none", got.result.BaseComparison, room.runs)
				}
			} else {
				wantRuns := []baseRun{{
					ordinal: tc.wantOrdinal,
					baseSHA: opts.BaseSHA,
					argv:    []string{"go", strconv.Itoa(tc.wantOrdinal)},
					files:   map[string]bool{"README.md": true, "main.go": false, "ran": false},
				}}
				if len(room.runs) == 1 && len(room.runs[0].beside) == 0 {
					room.runs[0].beside = nil
				}
				if !reflect.DeepEqual(room.runs, wantRuns) {
					t.Fatalf("base runs = %+v, want %+v", room.runs, wantRuns)
				}
				comp := got.result.BaseComparison
				if comp == nil || comp.Outcome != BaseOutcomePassed || comp.BaseSHA != opts.BaseSHA ||
					comp.Command() != "go "+strconv.Itoa(tc.wantOrdinal) {
					t.Fatalf("comparison = %+v", comp)
				}
				got.result.BaseComparison = nil
			}
			requireSame(t, got, want)
		})
	}
}
