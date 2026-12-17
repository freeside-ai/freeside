package ward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const agyUsageSpikeAnswer = `{
  "status": "SUCCESS",
  "num_turns": 0,
  "usage": {"input_tokens": 0, "output_tokens": 0, "cached_tokens": 0, "total_tokens": 0},
  "command": {"name": "usage", "data": {"groups": [
    {"name": "Gemini Models", "buckets": [
      {"id": "gemini-weekly", "name": "Weekly", "window": "weekly",
       "remaining_fraction": 0.8855281472206116, "reset_time": "2026-12-08T14:45:33Z"},
      {"id": "gemini-5h", "name": "5 hour", "window": "5h",
       "remaining_fraction": 0.9762495160102844, "reset_time": "2026-12-02T20:15:50Z"}
    ]},
    {"name": "Claude and GPT models", "buckets": [
      {"id": "3p-weekly", "name": "Weekly", "window": "weekly",
       "remaining_fraction": 1, "reset_time": "1970-01-01T00:00:00Z"},
      {"id": "3p-5h", "name": "5 hour", "window": "5h",
       "remaining_fraction": 1, "reset_time": "1970-01-01T00:00:00Z"}
    ]}
  ]}}
}`

func agyUsage(status int, answer string) agyGuestPlay {
	return func(_ context.Context, home map[string][]byte, _ io.Reader, stdout, stderr io.Writer) (int, error) {
		home[agySignInFile] = []byte(agyTestMarker + "-renewed")
		echoHome(home, stderr)
		_, _ = io.WriteString(stdout, answer)
		return status, nil
	}
}

func agyUsageSignedOut(_ context.Context, home map[string][]byte, _ io.Reader, stdout, _ io.Writer) (int, error) {
	echoHome(home, stdout)
	_, _ = fmt.Fprintln(stdout, "Please sign in to use Antigravity.")
	return 1, nil
}

type agyUsageFixture struct {
	rt        *agyStandIn
	gate      *fakeCLIHeldGate
	collector AntigravityUsageCollector
	request   UsageCollectionRequest
	bound     []RuntimeResourceNames
	released  []RuntimeResourceNames

	mu sync.Mutex
	at time.Time
}

func newAgyUsageFixture(t *testing.T, usage agyGuestPlay) *agyUsageFixture {
	t.Helper()
	fx := &agyUsageFixture{
		rt: newAgyStandIn(t), gate: &fakeCLIHeldGate{fakeLeaser: &fakeLeaser{}},
		at: time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC),
	}
	fx.rt.seedHome(agyTestVolume, map[string][]byte{agySignInFile: []byte(agyTestMarker + "-token")})
	fx.rt.guests[wardname.AgySettings] = agyStatus(0)
	fx.rt.guests[wardname.AgyUsage] = usage
	fx.request = UsageCollectionRequest{
		Enrollment: domain.ClientEnrollment{
			ID: testCLIHeldHome.EnrollmentID, AuthIdentityID: testCLIHeldIdentity,
			HarnessClient: domain.HarnessClientAntigravityCLI,
		},
		Generation: testCLIHeldHome.Generation,
	}
	fx.collector = AntigravityUsageCollector{
		Runtime: fx.rt, Image: agyTestImage, Gate: fx.gate,
		Authorize: func(_ context.Context, names RuntimeResourceNames) error {
			fx.bound = append(fx.bound, names)
			return nil
		},
		Release: func(_ context.Context, names RuntimeResourceNames) error {
			fx.released = append(fx.released, names)
			return nil
		},
		HomeVolume: func(_ context.Context, id domain.ClientEnrollmentID, generation int) (string, error) {
			if id != testCLIHeldHome.EnrollmentID || generation != testCLIHeldHome.Generation {
				return "", fmt.Errorf("no generation %d of %s", generation, id)
			}
			return agyTestVolume, nil
		},
		Now:    fx.now,
		config: agyTestConfig(),
	}
	return fx
}

func (fx *agyUsageFixture) now() time.Time {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.at
}

func (fx *agyUsageFixture) advance(d time.Duration) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.at = fx.at.Add(d)
}

func (fx *agyUsageFixture) collect(t *testing.T) (UsageCollection, error) {
	t.Helper()
	collection, err := fx.collector.CollectUsage(t.Context(), fx.request)
	fx.rt.mu.Lock()
	left := len(fx.rt.ctrs) + len(fx.rt.nets)
	fx.rt.mu.Unlock()
	if left != 0 {
		t.Errorf("left %d containers and networks behind", left)
	}
	if live := fx.gate.liveReadHolds(); live != 0 {
		t.Errorf("left %d read holds live", live)
	}
	return collection, err
}

func refuseWithFixedText(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("collection succeeded, want a failed attempt")
	}
	for _, leak := range []string{agyTestMarker, "Please sign in", "gemini", "garbage"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error %q carries the CLI's text %q", err, leak)
		}
	}
}

func TestAntigravityUsageCollectorMapsGoogleBuckets(t *testing.T) {
	t.Parallel()
	fx := newAgyUsageFixture(t, agyUsage(0, agyUsageSpikeAnswer))
	got, err := fx.collect(t)
	if err != nil {
		t.Fatalf("CollectUsage: %v", err)
	}
	if got.Availability != domain.AvailabilitySupported || got.Plan != nil || len(got.ModelWindows) != 0 {
		t.Errorf("collection = %+v, want supported with no plan and no model windows", got)
	}
	weekly, fiveHour := 7*24*time.Hour, 5*time.Hour
	want := map[string]struct {
		used   int
		length time.Duration
		reset  time.Time
	}{
		"gemini_weekly":    {11, weekly, time.Date(2026, 12, 8, 14, 45, 33, 0, time.UTC)},
		"gemini_five_hour": {2, fiveHour, time.Date(2026, 12, 2, 20, 15, 50, 0, time.UTC)},
	}
	if len(got.Windows) != len(want) {
		t.Fatalf("windows = %+v, want %v", got.Windows, slices.Sorted(maps.Keys(want)))
	}
	for _, reading := range got.Windows {
		w, ok := want[reading.Window]
		switch {
		case !ok:
			t.Errorf("unexpected window %q", reading.Window)
		case reading.UsedPercent == nil || *reading.UsedPercent != w.used:
			t.Errorf("%s used = %v, want %d", reading.Window, reading.UsedPercent, w.used)
		case reading.Length == nil || *reading.Length != w.length:
			t.Errorf("%s length = %v, want %s", reading.Window, reading.Length, w.length)
		case reading.ResetsAt == nil || !reading.ResetsAt.Equal(w.reset):
			t.Errorf("%s resets = %v, want %s", reading.Window, reading.ResetsAt, w.reset)
		case reading.Status != domain.WindowStatusAllowed:
			t.Errorf("%s status = %q, want allowed", reading.Window, reading.Status)
		case reading.EnrollmentID != fx.request.Enrollment.ID || reading.Generation != fx.request.Generation:
			t.Errorf("%s stamped %s/%d, want the request's", reading.Window, reading.EnrollmentID, reading.Generation)
		}
		if err := reading.Validate(); err != nil {
			t.Errorf("%s does not validate: %v", reading.Window, err)
		}
	}
	if !strings.Contains(got.Detail, "3p-5h, 3p-weekly") || strings.Contains(got.Detail, agyTestMarker) {
		t.Errorf("detail = %q, want the dropped buckets named and nothing else of the CLI's", got.Detail)
	}
}

func TestAntigravityUsageCollectorReadsAnEpochResetAsUnknown(t *testing.T) {
	t.Parallel()
	answer := `{"num_turns":0,"usage":{"total_tokens":0},"command":{"data":{"groups":[{"buckets":[
		{"id":"gemini-5h","window":"5h","remaining_fraction":0,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`
	got, err := newAgyUsageFixture(t, agyUsage(0, answer)).collect(t)
	if err != nil {
		t.Fatalf("CollectUsage: %v", err)
	}
	if len(got.Windows) != 1 || got.Windows[0].ResetsAt != nil || got.Windows[0].Status != domain.WindowStatusExhausted {
		t.Fatalf("windows = %+v, want one exhausted window with no reset", got.Windows)
	}
}

func TestAntigravityUsageCollectorReadsTheHomeReadOnlyAndWritesNothing(t *testing.T) {
	t.Parallel()
	fx := newAgyUsageFixture(t, agyUsage(0, agyUsageSpikeAnswer))
	before := fx.rt.home(agyTestVolume)
	if _, err := fx.collect(t); err != nil {
		t.Fatalf("CollectUsage: %v", err)
	}
	var usage []ContainerSpec
	for _, spec := range fx.rt.specs {
		for _, arg := range spec.Command {
			if strings.Contains(arg, "acp") {
				t.Errorf("guest %s runs %q, which names ACP", spec.Name, spec.Command)
			}
		}
		if len(spec.Mounts) != 1 || !spec.Mounts[0].ReadOnly || spec.Mounts[0].Source != agyTestVolume {
			t.Errorf("guest %s mounts %+v, want the home alone, read-only", spec.Name, spec.Mounts)
		}
		if strings.HasSuffix(spec.Name, "-"+wardname.AgyUsage) {
			usage = append(usage, spec)
		}
	}
	if len(usage) != 1 || !slices.Equal(usage[0].Command, []string{antigravityBinary, "usage", "--json"}) {
		t.Fatalf("usage guests = %+v, want one running exactly agy usage --json", usage)
	}
	if after := fx.rt.home(agyTestVolume); !maps.EqualFunc(before, after, slices.Equal) {
		t.Errorf("the home changed: %v, want %v", after, before)
	}
}

func TestAntigravityUsageCollectorBindsItsGuestsToTheRigAndReleasesThem(t *testing.T) {
	t.Parallel()
	fx := newAgyUsageFixture(t, agyUsage(0, agyUsageSpikeAnswer))
	if _, err := fx.collect(t); err != nil {
		t.Fatalf("CollectUsage: %v", err)
	}
	var bound []string
	for _, names := range fx.bound {
		bound = append(bound, names.Containers...)
	}
	if len(bound) != len(fx.rt.specs) {
		t.Fatalf("bound %v, want every created guest", bound)
	}
	for _, spec := range fx.rt.specs {
		if !slices.Contains(bound, spec.Name) {
			t.Errorf("guest %s was created without being bound to the rig", spec.Name)
		}
	}
	if !slices.EqualFunc(fx.bound, fx.released, func(a, b RuntimeResourceNames) bool {
		return slices.Equal(a.Containers, b.Containers) && slices.Equal(a.Networks, b.Networks)
	}) {
		t.Errorf("released %v, want every bound guest %v", fx.released, fx.bound)
	}
}

func TestAntigravityUsageCollectorRefusesAnAnswerThatReachedAModel(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"a turn":       strings.Replace(agyUsageSpikeAnswer, `"num_turns": 0`, `"num_turns": 1`, 1),
		"tokens":       strings.Replace(agyUsageSpikeAnswer, `"total_tokens": 0`, `"total_tokens": 9812`, 1),
		"input tokens": strings.Replace(agyUsageSpikeAnswer, `"input_tokens": 0`, `"input_tokens": 12`, 1),
		"unknown":      strings.Replace(agyUsageSpikeAnswer, `"num_turns": 0,`, ``, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := newAgyUsageFixture(t, agyUsage(0, answer)).collect(t)
			refuseWithFixedText(t, err)
		})
	}
}

func TestAntigravityUsageCollectorSignedOut(t *testing.T) {
	t.Parallel()
	fx := newAgyUsageFixture(t, agyUsageSignedOut)
	_, err := fx.collect(t)
	refuseWithFixedText(t, err)
	if len(fx.gate.lapsed) != 1 || fx.gate.lapsed[0].Generation != fx.request.Generation {
		t.Errorf("lapses recorded = %+v, want one on the generation it read", fx.gate.lapsed)
	}
	if !errors.Is(err, ErrAntigravitySignedOut) || !strings.Contains(err.Error(), "freesided auth re-enroll") {
		t.Fatalf("CollectUsage = %v, want %v naming freesided auth re-enroll", err, ErrAntigravitySignedOut)
	}
}

func TestAntigravityUsageCollectorUndecodableOutput(t *testing.T) {
	t.Parallel()
	for name, play := range map[string]agyGuestPlay{
		"garbage":           agyUsage(0, "garbage "+agyTestMarker),
		"fraction above 1":  agyUsage(0, strings.ReplaceAll(agyUsageSpikeAnswer, `"remaining_fraction": 0.`, `"remaining_fraction": 1.`)),
		"another exit":      agyUsage(2, agyUsageSpikeAnswer),
		"no Google buckets": agyUsage(0, strings.ReplaceAll(agyUsageSpikeAnswer, `"id": "gemini-`, `"id": "gemini-x-`)),
		"one malformed Google bucket": agyUsage(0,
			strings.Replace(agyUsageSpikeAnswer, `"2026-12-02T20:15:50Z"`, `"soon"`, 1)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := newAgyUsageFixture(t, play).collect(t)
			refuseWithFixedText(t, err)
		})
	}
}

func TestAntigravityUsageCollectorNeedsAUsageReadingApproval(t *testing.T) {
	t.Parallel()
	fx := newAgyUsageFixture(t, agyUsage(0, agyUsageSpikeAnswer))
	fx.gate.refuse = fmt.Errorf("antigravity usage_reading call: %w", domain.ErrAntigravityCallNotApproved)
	_, err := fx.collect(t)
	if !errors.Is(err, ErrAntigravityUsageNotApproved) || !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("CollectUsage = %v, want %v", err, ErrAntigravityUsageNotApproved)
	}
	if !slices.Equal(fx.gate.kinds, []domain.AntigravityCallKind{domain.AntigravityCallUsageReading}) {
		t.Errorf("gate call kinds = %v, want usage_reading", fx.gate.kinds)
	}
	if len(fx.rt.specs) != 0 {
		t.Errorf("created %d guests, want none", len(fx.rt.specs))
	}
}

func TestAntigravityUsageCollectorDiscardsAReadingAfterItsHoldEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		during func(fx *agyUsageFixture)
		want   error
	}{
		"window ended":     {func(fx *agyUsageFixture) { fx.advance(antigravityUsageHoldWindow) }, ErrLeaseWindowEnded},
		"generation moved": {func(fx *agyUsageFixture) { fx.gate.withdrawn = ErrCLIHeldHomeMoved }, ErrCLIHeldHomeMoved},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var fx *agyUsageFixture
			answer := agyUsage(0, agyUsageSpikeAnswer)
			fx = newAgyUsageFixture(t, func(
				ctx context.Context, home map[string][]byte, stdin io.Reader, stdout, stderr io.Writer,
			) (int, error) {
				tc.during(fx)
				return answer(ctx, home, stdin, stdout, stderr)
			})
			got, err := fx.collect(t)
			if !errors.Is(err, tc.want) || len(got.Windows) != 0 {
				t.Fatalf("CollectUsage = %+v, %v; want no reading and %v", got, err, tc.want)
			}
		})
	}
}
