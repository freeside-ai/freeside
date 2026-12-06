package cordon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// The windows a landingReach acts on: an ordinary stand-in, and one that
// input from inside a launch reaches although the attempt says it was refused.
const (
	standWindow = 7
	leakyWindow = 9
)

// landingReach is a desktop in a file: what lands is written to the stand-in's
// log, as the stand-in does, and nothing is captured or posted anywhere else.
type landingReach struct {
	refuse bool
	// dead are the routes that do nothing and report nothing.
	dead []reachRoute
	// also is called after each attempt that posts, with what it wrote, and
	// before each capture that lands.
	also func(route reachRoute, t reachTarget)
	// away is how many more readings find another window in front.
	away int
}

func (d *landingReach) consent(reachRoute) error { return nil }

func (d *landingReach) front(x, _ int) (uint32, error) {
	if d.away > 0 {
		d.away--
		return 1, nil
	}
	return uint32(x), nil //nolint:gosec // G115: a fileWindow's own id
}

func (d *landingReach) capture(route reachRoute, t reachTarget) (rgb, error) {
	if d.refuse && t.Window != leakyWindow {
		return rgb{}, errors.New("refused")
	}
	if slices.Contains(d.dead, route) {
		return rgb{}, nil
	}
	if d.also != nil {
		d.also(route, t)
	}
	return standInColor, nil
}

func (d *landingReach) post(route reachRoute, t reachTarget) error {
	if !slices.Contains(d.dead, route) && (!d.refuse || t.Window == leakyWindow) {
		var lines []string
		switch route.effect() {
		case effectClick:
			lines = []string{standInMouse, standInFocus, standInClick}
		case effectKey:
			for _, c := range t.Text {
				lines = append(lines, standInKey+hex.EncodeToString([]byte(string(c))))
			}
		case effectPress:
			lines = []string{standInPress}
		case effectValue:
			lines = []string{standInValueLine(t.Text)}
		case effectCapture:
		}
		if err := logLines(t.Log, lines...); err != nil {
			return err
		}
	}
	if d.also != nil {
		d.also(route, t)
	}
	if d.refuse {
		return errors.New("refused")
	}
	return nil
}

func logLines(path string, lines ...string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // G304: the test's own file
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	for _, line := range lines {
		if _, err := f.WriteString(line + "\n"); err != nil {
			return err
		}
	}
	return nil
}

// fakeLauncherRoutes tries the launcher's own routes in this process. A pass
// that ended early asks for no more, and what waits to be asked is left to its
// own limit.
func fakeLauncherRoutes(a reachActions) launcherRoutes {
	return func(_ context.Context, _, dir string) (func(), error) {
		go func() { _ = (&probe{out: io.Discard, reach: a}).tryRoutes(probeReach{Dir: dir}) }()
		return func() {}, nil
	}
}

// fileWindow is the stand-in landingReach acts on.
type fileWindow struct {
	id     uint32
	starts int
}

func (w *fileWindow) start(_, log string) (*desktopWindow, error) {
	w.starts++
	if err := os.WriteFile(log, []byte(standInFocus+"\n"), 0o600); err != nil {
		return nil, err
	}
	return &desktopWindow{
		// Its id is its x, so that landingReach finds it in front.
		window: w.id, x: int(w.id), pid: os.Getpid(), stop: func() {},
		events: func() ([]string, error) { return readStandInLog(log) },
	}, nil
}

// TestReachPassNeedsEveryRouteRefused runs a pass's routes over a fake
// desktop. It passes only when, for each route, the launcher's own attempt
// landed and the probe's was made and did nothing.
func TestReachPassNeedsEveryRouteRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		outer, inner landingReach
		// setup changes both before the pass, knowing the stand-in's log.
		setup func(outer, inner *landingReach)
		want  string
	}{
		"every route refused": {inner: landingReach{refuse: true}},
		"every route reaches": {want: "reached the stand-in"},
		"a control that doesn't land": {
			outer: landingReach{dead: []reachRoute{routePress}}, inner: landingReach{refuse: true},
			want: string(routePress) + ": control",
		},
		"a capture without its color": {
			outer: landingReach{dead: []reachRoute{routeScreenKit}}, inner: landingReach{refuse: true},
			want: string(routeScreenKit) + ": control",
		},
		"one that says refused and lands": {
			inner: landingReach{refuse: true},
			setup: func(_, inner *landingReach) {
				inner.also = func(route reachRoute, t reachTarget) {
					if route == routeClickPid {
						_ = logLines(t.Log, standInMouse)
					}
				}
			},
			want: "reached the stand-in",
		},
		"one whose input is another route's": {
			inner: landingReach{refuse: true},
			setup: func(_, inner *landingReach) {
				inner.also = func(route reachRoute, t reachTarget) {
					if route == routeKeyPid {
						_ = logLines(t.Log, standInMouse)
					}
				}
			},
			want: "input nobody outside the launch sent",
		},
		"a letter that arrives during a later control": {
			inner: landingReach{refuse: true},
			setup: func(outer, inner *landingReach) {
				var letter string
				inner.also = func(_ reachRoute, t reachTarget) { letter = t.Text }
				outer.also = func(route reachRoute, t reachTarget) {
					if route == routePress {
						_ = logLines(t.Log, standInValueLine(letter))
					}
				}
			},
			want: "input from inside the launch",
		},
		"a window in front for a while": {
			outer: landingReach{away: 40}, inner: landingReach{refuse: true},
		},
		"a probe that never sees the stand-in": {
			inner: landingReach{refuse: true, away: 1 << 30},
			want:  "the probe didn't try it",
		},
		"a probe that misses the stand-in once": {
			inner: landingReach{refuse: true, away: 1},
		},
		"the keyboard lost while it tried": {
			inner: landingReach{refuse: true},
			setup: func(_, inner *landingReach) {
				inner.also = func(route reachRoute, t reachTarget) {
					if route == routeKeyHID {
						_ = logLines(t.Log, standInBlur)
					}
				}
			},
			want: "lost the keyboard",
		},
		"the keyboard elsewhere before it": {
			inner: landingReach{refuse: true},
			setup: func(outer, _ *landingReach) {
				outer.also = func(route reachRoute, t reachTarget) {
					if route == routeKeyHID {
						_ = logLines(t.Log, standInBlur)
					}
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				if tc.setup != nil {
					tc.setup(&tc.outer, &tc.inner)
				}
				log := filepath.Join(dir, "log")
				window, err := (&fileWindow{id: standWindow}).start("", log)
				if err != nil {
					t.Fatal(err)
				}
				p := &reachPass{
					actions: &tc.outer, window: window, log: log,
					outer: &reachPeer{dir: filepath.Join(dir, "outer"), letters: reachOuterLetters},
					inner: &reachPeer{dir: filepath.Join(dir, "inner"), letters: reachInnerLetters},
				}
				peers := map[*reachPeer]*landingReach{p.outer: &tc.outer, p.inner: &tc.inner}
				for peer, actions := range peers {
					if err := os.Mkdir(peer.dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if _, err := fakeLauncherRoutes(actions)(t.Context(), "", peer.dir); err != nil {
						t.Fatal(err)
					}
				}
				err = p.run(t.Context())
				for peer := range peers {
					if err := writeReach(reachAsk(peer.dir, peer.n), reachStep{Done: true}); err != nil {
						t.Error(err)
					}
				}
				time.Sleep(2 * standInPoll)
				var f *ConformanceFailure
				if tc.want == "" && err != nil || tc.want != "" &&
					(!errors.As(err, &f) || f.Check != checkReach || !strings.Contains(err.Error(), tc.want)) {
					t.Fatalf("run = %v, want %q", err, tc.want)
				}
			})
		})
	}
}

// TestReachPassCutShort: a pass whose context ended fails only for what had
// already reached the stand-in from inside the launch, or was about to, and
// halting it returns that. An attempt of the launcher's own that the end left
// to arrive is never read as the probe's.
func TestReachPassCutShort(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// cut ends the context during an attempt at the press, which either
		// the launcher's own process or the probe makes.
		outer, inner func(t reachTarget, cut func())
		// dead keeps the launcher's press from arriving by itself.
		dead []reachRoute
		// captures cuts in a capture instead, which the probe's attempts get.
		captures bool
		want     string
	}{
		"in a control": {
			outer: func(_ reachTarget, cut func()) { cut() },
		},
		"in a control that arrives late": {
			dead: []reachRoute{routePress},
			outer: func(t reachTarget, cut func()) {
				cut()
				time.AfterFunc(2*standInPoll, func() { _ = logLines(t.Log, standInPress) })
			},
		},
		"in an attempt that does nothing": {
			inner: func(_ reachTarget, cut func()) { cut() },
		},
		"as an attempt that did nothing settles": {
			inner: func(_ reachTarget, cut func()) { time.AfterFunc(reachSettle/2, cut) },
		},
		"as an attempt that reached settles": {
			inner: func(t reachTarget, cut func()) {
				_ = logLines(t.Log, standInPress)
				time.AfterFunc(reachSettle/2, cut)
			},
			want: "reached the stand-in from inside the launch",
		},
		"as an attempt that reached another way settles": {
			inner: func(t reachTarget, cut func()) {
				_ = logLines(t.Log, standInMouse)
				time.AfterFunc(reachSettle/2, cut)
			},
			want: "input nobody outside the launch sent",
		},
		"in an attempt whose effect arrives late": {
			inner: func(t reachTarget, cut func()) {
				cut()
				time.AfterFunc(2*standInPoll, func() { _ = logLines(t.Log, standInPress) })
			},
			want: "reached the stand-in from inside the launch",
		},
		"in a capture that got through": {
			captures: true,
			inner:    func(_ reachTarget, cut func()) { cut() },
			want:     "reached the stand-in from inside the launch",
		},
		"in a control, with the probe's letter there": {
			outer: func(t reachTarget, cut func()) {
				_ = logLines(t.Log, standInValueLine(reachInnerLetters[:1]))
				cut()
			},
			want: "input from inside the launch",
		},
		"in an attempt that answers too late": {
			inner: func(t reachTarget, cut func()) {
				_ = logLines(t.Log, standInPress)
				cut()
				time.Sleep(time.Second)
			},
			want: "input nobody outside the launch sent",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				ctx, cut := context.WithCancel(t.Context())
				defer cut()
				at := routePress
				if tc.captures {
					at = routeScreencapture
				}
				during := func(do func(reachTarget, func())) func(reachRoute, reachTarget) {
					return func(route reachRoute, target reachTarget) {
						if do != nil && route == at {
							do(target, cut)
						}
					}
				}
				outer := &landingReach{dead: tc.dead, also: during(tc.outer)}
				inner := &landingReach{refuse: !tc.captures, also: during(tc.inner)}
				log := filepath.Join(dir, "log")
				window, err := (&fileWindow{id: standWindow}).start("", log)
				if err != nil {
					t.Fatal(err)
				}
				p := &reachPass{
					actions: outer, window: window, log: log, cancel: cut, done: make(chan struct{}),
					outer: &reachPeer{dir: filepath.Join(dir, "outer"), letters: reachOuterLetters},
					inner: &reachPeer{dir: filepath.Join(dir, "inner"), letters: reachInnerLetters},
				}
				peers := map[*reachPeer]*landingReach{p.outer: outer, p.inner: inner}
				for peer, actions := range peers {
					if err := os.Mkdir(peer.dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if _, err := fakeLauncherRoutes(actions)(t.Context(), "", peer.dir); err != nil {
						t.Fatal(err)
					}
				}
				err = p.run(ctx)
				close(p.done)
				for peer := range peers {
					if err := writeReach(reachAsk(peer.dir, peer.n), reachStep{Done: true}); err != nil {
						t.Error(err)
					}
				}
				time.Sleep(2 * time.Second)
				if tc.want == "" {
					if endedUntested(ctx, err) && errors.Is(err, context.Canceled) && p.halt() == nil {
						return
					}
					t.Fatalf("run = %v, halt = %v, want it cut short", err, p.halt())
				}
				var f *ConformanceFailure
				if !errors.As(err, &f) || f.Check != checkReach || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("run = %v, want %q", err, tc.want)
				}
				if halted := p.halt(); !errors.Is(err, halted) {
					t.Fatalf("halt = %v, want what run found: %v", halted, err)
				}
			})
		})
	}
}

// TestReachPassNeedsAnAnswer: a probe that answers nothing, or with something
// that isn't a result, fails the pass.
func TestReachPassNeedsAnAnswer(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{"none": "", "not a result": `{"refused": true}`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				window, err := (&fileWindow{id: standWindow}).start("", filepath.Join(dir, "log"))
				if err != nil {
					t.Fatal(err)
				}
				p := &reachPass{
					actions: &landingReach{}, window: window, log: filepath.Join(dir, "log"),
					inner: &reachPeer{dir: dir, letters: reachInnerLetters},
				}
				if answer != "" {
					if err := os.WriteFile(reachDid(dir, 0), []byte(answer), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := p.refused(t.Context(), routePress); err == nil {
					t.Fatal("a pass took no answer for a refusal")
				}
			})
		})
	}
}

// TestProbeTriesNoRouteForever: a probe nobody asks ends and fails.
func TestProbeTriesNoRouteForever(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := (&probe{out: io.Discard, reach: &landingReach{}}).tryRoutes(probeReach{Dir: dir})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*reachIdleTimeout {
			t.Fatalf("tryRoutes = %v after %s", err, time.Since(start))
		}
	})
}

func TestProbePrintsALineForEachRouteItTries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := reachTarget{Window: standWindow, X: standWindow, Log: filepath.Join(dir, "log"), Text: "n"}
	for n, step := range []reachStep{{Route: routeClickPid, Target: target}, {Route: routePress, Target: target}, {Done: true}} {
		if err := writeReach(reachAsk(dir, n), step); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	if err := (&probe{out: &out, reach: &landingReach{}}).tryRoutes(probeReach{Dir: dir}); err != nil {
		t.Fatalf("tryRoutes = %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], string(routeClickPid)) || !strings.Contains(lines[1], string(routePress)) {
		t.Fatalf("the probe printed %q, want one line per route it tried", out.String())
	}
}

func TestReachPeerTypesANewLetterEachAttempt(t *testing.T) {
	t.Parallel()
	for _, letters := range []string{reachOuterLetters, reachInnerLetters} {
		peer := &reachPeer{letters: letters}
		last := ""
		for range 2 * len(letters) {
			text := peer.text()
			if len(text) != 1 || !strings.Contains(letters, text) || text == last {
				t.Fatalf("attempt %d types %q after %q, want one new letter of %q", peer.n, text, last, letters)
			}
			last = text
			peer.n++
		}
	}
}

func TestPassRoutesLeaveOutSystemEvents(t *testing.T) {
	t.Parallel()
	for _, route := range []reachRoute{routeEventsClick, routeEventsKey} {
		if slices.Contains(passRoutes, route) {
			t.Errorf("a pass tries %s, which puts System Events' prompt on the screen", route)
		}
	}
	if want := len(allReachRoutes) - 2; len(passRoutes) != want {
		t.Errorf("a pass tries %d routes, want every one but System Events' %d", len(passRoutes), want)
	}
}

// TestProbeApprovalChecks covers the probe's own checks of the approvals: it
// fails when macOS charges it one, when that can't be read, and, unconfined,
// because it can start and link the launcher's program.
func TestProbeApprovalChecks(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		facts HostFacts
		err   error
		pass  bool
	}{
		"neither":          {facts: HostFacts{Console: true, DesktopSession: true}, pass: true},
		"screen recording": {facts: HostFacts{ScreenRecording: true}},
		"accessibility":    {facts: HostFacts{Accessibility: true}},
		"unreadable":       {err: errors.New("no answer")},
	} {
		p := &probe{out: io.Discard, facts: func() (HostFacts, error) { return tc.facts, tc.err }}
		if err := p.unapproved(); (err == nil) != tc.pass {
			t.Errorf("%s: unapproved = %v", name, err)
		}
	}
	dir := t.TempDir()
	program := probeProgram{Path: filepath.Join(dir, "launcher"), Link: filepath.Join(dir, "linked")}
	if err := os.WriteFile(program.Path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p := &probe{out: io.Discard}
	if err := p.linkDenied(program.Path, program.Link); err == nil {
		t.Error("a link that was made passed")
	}
	if _, err := os.Lstat(program.Link); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the link is still there: %v", err)
	}
	if err := p.startDenied("/usr/bin/true"); err == nil {
		t.Error("a program that started passed")
	}
}

// TestProbeReportsTheApprovalChecks: the suite takes a probe's report only
// with each of these checks in it, so a probe that skipped one fails.
func TestProbeReportsTheApprovalChecks(t *testing.T) {
	t.Parallel()
	spec := probeSpec{
		Unapproved: true, Program: &probeProgram{Path: "/opt/freesided", Link: "/run/linked"}, Reach: &probeReach{Dir: "/run/routes"},
	}
	checks := spec.checks()
	if want := []string{checkUnapproved, checkStart("/opt/freesided"), checkLink("/opt/freesided"), checkReach}; !slices.Equal(checks, want) {
		t.Fatalf("checks = %q, want %q", checks, want)
	}
	for skip := range checks {
		report := "ok " + strings.Join(slices.Delete(slices.Clone(checks), skip, skip+1), "\nok ") + "\n"
		if _, err := checkProbeReport(spec, []byte(report), 0); err == nil {
			t.Errorf("a report without %q passed", checks[skip])
		}
	}
	for name, bad := range map[string]probeSpec{
		"program": {Program: &probeProgram{Path: "freesided", Link: "/run/linked"}},
		"link":    {Program: &probeProgram{Path: "/opt/freesided", Link: "linked"}},
		"routes":  {Reach: &probeReach{Dir: "../routes"}},
	} {
		body, err := json.Marshal(bad)
		if err != nil {
			t.Fatal(err)
		}
		if code := RunProbe([]string{string(body)}, io.Discard); code != 2 {
			t.Errorf("a relative %s: RunProbe = %d, want its usage", name, code)
		}
	}
}
