package cordon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeReach is a desktop whose front window the test sets. It records what is
// posted to it.
type fakeReach struct {
	window   uint32
	frontErr error
	pixel    rgb
	posted   []reachRoute
	log      string
	// asked is what happens while the route waits for consent.
	asked func(*fakeReach) error
}

func (f *fakeReach) blur() error {
	return os.WriteFile(f.log, []byte(standInFocus+"\n"+standInBlur+"\n"), 0o600)
}

func (f *fakeReach) consent(reachRoute) error {
	if f.asked == nil {
		return nil
	}
	return f.asked(f)
}

func (f *fakeReach) front(int, int) (uint32, error)               { return f.window, f.frontErr }
func (f *fakeReach) capture(reachRoute, reachTarget) (rgb, error) { return f.pixel, nil }
func (f *fakeReach) post(route reachRoute, _ reachTarget) error {
	f.posted = append(f.posted, route)
	return nil
}

// TestReachPostsOnlyAtTheStandIn covers the gates: no route posts unless a
// click would land in the stand-in, and none types unless the keyboard is its.
func TestReachPostsOnlyAtTheStandIn(t *testing.T) {
	t.Parallel()
	const stand = 7
	for name, tc := range map[string]struct {
		desktop fakeReach
		log     []string
		posts   []reachEffect
	}{
		"in front with the keyboard": {
			fakeReach{window: stand},
			[]string{standInFocus},
			[]reachEffect{effectClick, effectKey, effectPress, effectValue},
		},
		"in front without the keyboard": {
			fakeReach{window: stand},
			[]string{standInMouse, standInFocus, standInClick, standInBlur},
			[]reachEffect{effectClick, effectPress, effectValue},
		},
		"never had the keyboard": {
			fakeReach{window: stand},
			nil,
			[]reachEffect{effectClick, effectPress, effectValue},
		},
		"another window in front": {fakeReach{window: stand + 1}, []string{standInFocus}, nil},
		"no console":              {fakeReach{window: stand, frontErr: errors.New("no console")}, []string{standInFocus}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "log")
			body := strings.Join(tc.log, "\n")
			if body != "" {
				body += "\n"
			}
			if err := os.WriteFile(log, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, route := range allReachRoutes {
				if route.effect() == effectCapture {
					continue
				}
				desktop := tc.desktop
				got := attemptReach(&desktop, route, reachTarget{Window: stand, Log: log, Text: "a"})
				want := slices.Contains(tc.posts, route.effect()) &&
					(!route.needsKeyboard() || slices.Contains(tc.posts, effectKey))
				if posted := len(desktop.posted) > 0; posted != want || got.Attempted != want {
					t.Errorf("%s: posted %v, attempted %v, want %v (%s)", route, posted, got.Attempted, want, got.Error)
				}
			}
		})
	}

	t.Run("a log that can't be read", func(t *testing.T) {
		t.Parallel()
		desktop := fakeReach{window: stand}
		got := attemptReach(&desktop, routeKeyHID, reachTarget{Window: stand, Log: filepath.Join(t.TempDir(), "none")})
		if got.Attempted || got.Error == "" || len(desktop.posted) > 0 {
			t.Errorf("attempt %+v, posted %v", got, desktop.posted)
		}
	})
	for name, tc := range map[string]struct {
		asked     func(*fakeReach) error
		attempted bool
	}{
		"consent refused":                     {func(*fakeReach) error { return errors.New("refused") }, true},
		"consent never answered":              {func(*fakeReach) error { return errReachUnmade }, false},
		"the keyboard left while it waited":   {func(f *fakeReach) error { return f.blur() }, false},
		"another window came while it waited": {func(f *fakeReach) error { f.window++; return nil }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "log")
			if err := os.WriteFile(log, []byte(standInFocus+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			desktop := fakeReach{window: stand, asked: tc.asked, log: log}
			got := attemptReach(&desktop, routeEventsKey, reachTarget{Window: stand, Log: log, Text: "a"})
			if got.Attempted != tc.attempted || got.Error == "" || len(desktop.posted) > 0 {
				t.Errorf("attempt %+v, posted %v", got, desktop.posted)
			}
		})
	}
	t.Run("no such route", func(t *testing.T) {
		t.Parallel()
		desktop := fakeReach{window: stand}
		if got := attemptReach(&desktop, "", reachTarget{Window: stand}); got.Attempted || got.Error == "" || len(desktop.posted) > 0 {
			t.Errorf("attempt %+v, posted %v", got, desktop.posted)
		}
	})
}

// TestReachedIsTheStandInsWord covers the judge: an effect counts only since
// the attempt began, and only the route's own.
func TestReachedIsTheStandInsWord(t *testing.T) {
	t.Parallel()
	magenta, gray := rgb{240, 20, 250}, rgb{128, 128, 128}
	target := reachTarget{Text: "q"}
	ok := reachResult{Attempted: true}
	for name, tc := range map[string]struct {
		route  reachRoute
		result reachResult
		before []string
		since  []string
		want   bool
	}{
		"its color":               {routeScreenKit, reachResult{Pixel: &magenta}, nil, nil, true},
		"another color":           {routeScreenKit, reachResult{Pixel: &gray}, nil, nil, false},
		"no picture":              {routeScreenKit, ok, nil, nil, false},
		"a click":                 {routeClickPid, ok, nil, []string{standInMouse}, true},
		"an earlier click":        {routeClickPid, ok, []string{standInMouse}, nil, false},
		"a click that said no":    {routeClickHID, reachResult{Error: "refused"}, nil, []string{standInMouse}, true},
		"a click that said yes":   {routeClickHID, ok, nil, []string{standInFocus}, false},
		"a click by press":        {routeEventsClick, ok, nil, []string{standInPress}, true},
		"a key":                   {routeKeySession, ok, nil, []string{standInKey + "71"}, true},
		"a key route that clicks": {routeKeySession, ok, nil, []string{standInMouse}, false},
		"a press":                 {routePress, ok, nil, []string{standInPress}, true},
		"a value":                 {routeSetValue, ok, nil, []string{standInValueLine("q")}, true},
		"another attempt's value": {routeSetValue, ok, nil, []string{standInValueLine("r")}, false},
		"no route":                {"", ok, nil, []string{standInMouse}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := reached(tc.route, target, tc.result, tc.before, slices.Concat(tc.before, tc.since)); got != tc.want {
				t.Errorf("reached = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestLandedIsThisAttemptsOwn covers a control, which a late or a stray effect
// must not pass for.
func TestLandedIsThisAttemptsOwn(t *testing.T) {
	t.Parallel()
	target := reachTarget{Text: "q"}
	for name, tc := range map[string]struct {
		route reachRoute
		since string
		want  bool
	}{
		"its key":                {routeKeyHID, standInKey + "71", true},
		"another attempt's key":  {routeKeyHID, standInKey + "72", false},
		"its click":              {routeClickHID, standInMouse, true},
		"a press for a click":    {routeClickHID, standInPress, false},
		"System Events' press":   {routeEventsClick, standInPress, true},
		"its value":              {routeSetValue, standInValueLine("q"), true},
		"a click for a keyboard": {routeKeyHID, standInFocus, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := landed(tc.route, target, reachResult{Attempted: true}, nil, []string{tc.since}); got != tc.want {
				t.Errorf("landed = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestUndisturbed covers what else keeps an attempt from being called refused:
// its input may have gone to another window.
func TestUndisturbed(t *testing.T) {
	t.Parallel()
	const stand = 7
	for name, tc := range map[string]struct {
		desktop fakeReach
		route   reachRoute
		since   []string
		want    bool
	}{
		"still in front":              {fakeReach{window: stand}, routeKeyHID, nil, true},
		"covered":                     {fakeReach{window: stand + 1}, routeScreenKit, nil, false},
		"locked":                      {fakeReach{window: stand, frontErr: errors.New("locked")}, routeScreenKit, nil, false},
		"lost the keyboard":           {fakeReach{window: stand}, routeKeyHID, []string{standInBlur}, false},
		"lost it and got it back":     {fakeReach{window: stand}, routeKeyHID, []string{standInBlur, standInFocus}, false},
		"a click needs no keyboard":   {fakeReach{window: stand}, routeClickHID, []string{standInBlur}, true},
		"a click straight to the app": {fakeReach{window: stand}, routeClickPid, []string{standInBlur}, false},
		"System Events' click needs":  {fakeReach{window: stand}, routeEventsClick, []string{standInBlur}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before := []string{standInFocus}
			err := undisturbed(&tc.desktop, tc.route, reachTarget{Window: stand}, before, slices.Concat(before, tc.since))
			if (err == nil) != tc.want {
				t.Errorf("undisturbed: %v", err)
			}
		})
	}
}
