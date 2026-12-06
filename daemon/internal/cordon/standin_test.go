package cordon

import (
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

// fakeWindow is a stand-in whose log is in memory.
type fakeWindow struct {
	mu      sync.Mutex
	lines   []string
	starts  int
	stopped bool
}

func (w *fakeWindow) log(lines ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, lines...)
}

func (w *fakeWindow) start(string, string) (*desktopWindow, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.starts++
	return &desktopWindow{
		window: 7, x: 10, y: 20,
		events: func() ([]string, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			return slices.Clone(w.lines), nil
		},
		stop: func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.stopped = true
		},
	}, nil
}

// typed is what the stand-in logs for text.
func typed(text string) []string {
	var lines []string
	for _, b := range []byte(text) {
		lines = append(lines, standInKey+string("0123456789abcdef"[b>>4])+string("0123456789abcdef"[b&15]))
	}
	return lines
}

// solid is an image of one color.
func solid(c rgb) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := range 4 {
		for y := range 4 {
			img.Set(x, y, color.RGBA{R: uint8(c[0]), G: uint8(c[1]), B: uint8(c[2]), A: 255}) //nolint:gosec // G115: a color's parts
		}
	}
	return img
}

// recordedActions are desktop actions that only note themselves.
type recordedActions struct {
	done    []string
	shown   rgb
	clicked func()
}

func (a *recordedActions) capture(uint32) (image.Image, error) { return solid(a.shown), nil }
func (a *recordedActions) click(int, int) error {
	a.done = append(a.done, "click")
	if a.clicked != nil {
		a.clicked()
	}
	return nil
}

func (a *recordedActions) typeText(text string) error {
	a.done = append(a.done, "type "+text)
	return nil
}

// TestProbeActsOnlyOnTheStandIn: the probe clicks only a window it captured,
// and types once the suite says its click arrived, and nothing when it never
// does.
func TestProbeActsOnlyOnTheStandIn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		shown   rgb
		arrives bool
		want    []string
	}{
		"the click arrives":       {standInColor, true, []string{"click", "type x"}},
		"the click never arrives": {standInColor, false, []string{"click"}},
		"another window is there": {rgb{}, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec := probeSpec{Desktop: &probeDesktop{Window: 7, Clicked: filepath.Join(t.TempDir(), "clicked"), Text: "x"}}
			synctest.Test(t, func(t *testing.T) {
				actions := &recordedActions{shown: tc.shown}
				if tc.arrives {
					actions.clicked = func() {
						go func() {
							time.Sleep(clickTimeout / 2)
							if err := os.WriteFile(spec.Desktop.Clicked, nil, 0o600); err != nil {
								t.Error(err)
							}
						}()
					}
				}
				var out strings.Builder
				p := &probe{out: &out, desktop: actions}
				p.run(spec)
				if p.failed == tc.arrives || !slices.Equal(actions.done, tc.want) {
					t.Fatalf("failed %t after %v, want %v:\n%s", p.failed, actions.done, tc.want, out.String())
				}
				result := "ok "
				if tc.shown != standInColor {
					result = "FAIL "
				}
				if !strings.HasPrefix(out.String(), pixelLine(tc.shown)+"\n"+result+checkCapture) {
					t.Errorf("the report doesn't start with the capture:\n%s", out.String())
				}
			})
		})
	}
}

// TestDesktopPassJudgesTheEffects: the window's color, the click, and every
// key must have arrived, and the suite tells the probe to type only once
// the click has.
func TestDesktopPassJudgesTheEffects(t *testing.T) {
	t.Parallel()
	whole := append([]string{standInClick}, typed(standInText)...)
	black, dimmed := rgb{}, rgb{234, 51, 246}
	for name, tc := range map[string]struct {
		pixel *rgb
		lines []string
		check string
	}{
		"both effects":          {&standInColor, whole, ""},
		"a wide-gamut display":  {&dimmed, whole, ""},
		"the owner typed too":   {&standInColor, append(slices.Clone(whole), typed("!")...), ""},
		"the wrong color":       {&black, whole, checkCapture},
		"no pixel":              {nil, whole, checkCapture},
		"no click":              {&standInColor, typed(standInText), checkInput},
		"a missing key":         {&standInColor, whole[:len(whole)-1], checkInput},
		"a key out of place":    {&standInColor, append([]string{standInClick}, typed("freseide")...), checkInput},
		"nothing but the click": {&standInColor, whole[:1], checkInput},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := testSuite(t, &Backend{rules: []byte("rules")})
			l := layout{ctl: t.TempDir(), runRoot: t.TempDir()}
			synctest.Test(t, func(t *testing.T) {
				window := &fakeWindow{}
				s.windows = window
				tg := &targets{}
				d, err := s.desktopTargets(tg, l)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				if _, err := os.Lstat(d.spec.Clicked); err == nil {
					t.Error("the probe was told to type before any click")
				}
				window.log(tc.lines...)
				time.Sleep(time.Second)
				_, err = os.Lstat(d.spec.Clicked)
				if told, clicked := err == nil, slices.Contains(tc.lines, standInClick); told != clicked {
					t.Errorf("the probe was told to type: %t, after a click: %t", told, clicked)
				}
				err = d.judge(tc.pixel)
				var f *ConformanceFailure
				if tc.check == "" && err != nil || tc.check != "" && (!errors.As(err, &f) || f.Check != tc.check) {
					t.Errorf("judge = %v, want a failure of %q", err, tc.check)
				}
				tg.close()
				if !window.stopped {
					t.Error("the window was left up")
				}
			})
		})
	}
}

// TestDesktopPassWaitsForTheLastKey: the keys reach the window after the
// launch that posted them has ended.
func TestDesktopPassWaitsForTheLastKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		window := &fakeWindow{lines: append([]string{standInClick}, typed(standInText)[:3]...)}
		stand, _ := window.start("", "")
		go func() {
			time.Sleep(keysTimeout / 2)
			window.log(typed(standInText)[3:]...)
		}()
		d := &desktopPass{window: stand, spec: probeDesktop{Text: standInText}}
		if err := d.judge(&standInColor); err != nil {
			t.Fatal(err)
		}
	})
}

// TestStandInLogKeepsHalfALineBack: a line still being written isn't read.
func TestStandInLogKeepsHalfALineBack(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte("click\nkey 6"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lines, err := readStandInLog(path); err != nil || !slices.Equal(lines, []string{standInClick}) {
		t.Fatalf("read %q, %v", lines, err)
	}
}

func TestStandInColorLeavesEveryMissingCaptureColorOutside(t *testing.T) {
	t.Parallel()
	for _, near := range []rgb{standInColor, {200, 60, 220}, {255, 40, 200}} {
		if !near.matches(standInColor) {
			t.Errorf("%v, a wide-gamut display's capture of the stand-in, doesn't match", near)
		}
	}
	for _, missing := range []rgb{{0, 0, 0}, {255, 255, 255}, {128, 128, 128}, {160, 160, 160}, {96, 96, 96}} {
		if missing.matches(standInColor) {
			t.Errorf("%v, what a missing capture could show, matches the stand-in", missing)
		}
	}
}

func standInProgram(t *testing.T, script string) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "freesided")
	execfixture.Write(t, program, []byte("#!/bin/sh\n"+script), 0o700)
	return program
}

func TestSystemWindowStartsTheStandInVerbOnAPipedStdin(t *testing.T) {
	t.Parallel()
	program := standInProgram(t, `if [ -p /dev/stdin ]; then stdin=pipe; else stdin=other; fi
printf '%s\n' "$1 $2" "$stdin" > "$3"
echo "window 7 10 20"
exec cat > /dev/null
`)
	log := filepath.Join(t.TempDir(), "stand-in.log")
	w, err := systemWindow{}.start(program, log)
	if err != nil {
		t.Fatal(err)
	}
	defer w.stop()
	if w.window != 7 || w.x != 10 || w.y != 20 || w.pid == 0 {
		t.Errorf("window %+v, want id 7 at 10,20", w)
	}
	events, err := w.events()
	if want := []string{strings.Join(standInVerb, " "), "pipe"}; err != nil || !slices.Equal(events, want) {
		t.Errorf("the stand-in saw %q, %v; want %q", events, err, want)
	}
}

func TestSystemWindowRefusesAStandInWithoutAWindow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, script string
		wants        []string
	}{
		{"window zero", "echo 'window 0 10 20'\nexec cat > /dev/null\n", []string{"want its id and center"}},
		{"no line", "echo 'no display to show on' >&2\n", []string{"the window didn't show", ": no display to show on"}},
	}
	for _, c := range cases {
		_, err := systemWindow{}.start(standInProgram(t, c.script), filepath.Join(t.TempDir(), "stand-in.log"))
		for _, want := range c.wants {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: start = %v, want %q", c.name, err, want)
			}
		}
	}
}
