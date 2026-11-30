package cordon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

// A desktop class's full pass proves capture and input by what they did to
// a window of the suite's own, the stand-in: the probe, inside the launch,
// captures that window, clicks it, and types, and the suite reads the color
// captured and the stand-in's own log. Neither tool's exit status says
// anything, since macOS drops input without the approval and reports none
// of it (docs/spikes/cordoned-shared-host.md, item 5).

// standInVerb is the arguments before the stand-in's log path: the daemon's
// own hidden verb (freesided cordon stand-in), which the test binary
// answers too (TestMain).
var standInVerb = []string{"cordon", "stand-in"}

const (
	// standInText is what the probe types.
	standInText = "freeside"
	// standInClick is the log's line for a click, written once the keyboard
	// is the window's; standInKey starts a key's, before its text in hex.
	standInClick = "click"
	standInKey   = "key "
	// standInMouse is the line of every mouse press, whoever has the keyboard.
	// standInFocus and standInBlur say the keyboard became the window's and
	// stopped being it. standInPress is an accessibility press, and standInSet
	// starts a set value's, before its text in hex.
	standInMouse = "mouse"
	standInFocus = "focus"
	standInBlur  = "blur"
	standInPress = "press"
	standInSet   = "value "
	// standInShowTimeout bounds the wait for the window to be on screen.
	standInShowTimeout = 10 * time.Second
	// clickTimeout bounds the probe's wait for the suite to have seen its
	// click, and keysTimeout the suite's wait, once the launch has ended,
	// for the last key.
	clickTimeout = 10 * time.Second
	keysTimeout  = 5 * time.Second
	standInPoll  = 50 * time.Millisecond
)

// rgb is a color's red, green, and blue, each 0 to 255.
type rgb [3]int

// standInColor fills the stand-in's window. A capture is in the display's
// color space, so a wide-gamut display's reads a little off it:
// standInTolerance is how far each part may be, which leaves every color a
// missing capture could show (black, white, gray) outside it.
var standInColor = rgb{255, 0, 255}

const standInTolerance = 96

func (c rgb) matches(want rgb) bool {
	for i := range c {
		if d := c[i] - want[i]; d < -standInTolerance || d > standInTolerance {
			return false
		}
	}
	return true
}

// standInValueLine is the log's line for a set value.
func standInValueLine(text string) string { return standInSet + hex.EncodeToString([]byte(text)) }

// desktopWindow is a running stand-in: its window's id, its process, and its
// center in the global display points input is posted in.
type desktopWindow struct {
	window uint32
	x, y   int
	pid    int
	// events is what the window got so far, a log line each.
	events func() ([]string, error)
	stop   func()
}

// windowHost starts the stand-in outside the launch, as a child of the
// suite's own process. Tests replace it.
type windowHost interface {
	// start shows the window from program, the daemon's executable, and
	// logs to log, a new file.
	start(program, log string) (*desktopWindow, error)
}

type systemWindow struct{}

func (systemWindow) start(program, log string) (_ *desktopWindow, err error) {
	args := append(slices.Clone(standInVerb), log)
	cmd := exec.CommandContext(context.Background(), program, args...) //nolint:gosec // G204: the daemon's own executable
	procbound.Bind(cmd, 0)
	// The stand-in ends when its stdin does, so this process's own end
	// can't leave the window up.
	if _, err := cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, outWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = out.Close() }()
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = outWriter, &stderr
	err = cmd.Start()
	_ = outWriter.Close()
	if err != nil {
		return nil, err
	}
	stop := func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	defer func() {
		if err != nil {
			stop()
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
	}()
	if err := out.SetReadDeadline(time.Now().Add(standInShowTimeout)); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(io.LimitReader(out, 128)).ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("the window didn't show: %w", err)
	}
	s := &desktopWindow{pid: cmd.Process.Pid, events: func() ([]string, error) { return readStandInLog(log) }, stop: stop}
	if _, err := fmt.Sscanf(line, "window %d %d %d\n", &s.window, &s.x, &s.y); err != nil || s.window == 0 {
		return nil, fmt.Errorf("the window's line %q: %w", line, errors.Join(err, errors.New("want its id and center")))
	}
	return s, nil
}

// readStandInLog is the log's whole lines; one still being written waits.
func readStandInLog(path string) ([]string, error) {
	body, err := os.ReadFile(path) //nolint:gosec // G304: the stand-in's log, in the probe launch's own ctl directory
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(body), "\n")
	return lines[:len(lines)-1], nil
}

// standInSaw reads events: whether the click arrived, and everything typed.
func standInSaw(events []string) (clicked bool, typed string) {
	for _, event := range events {
		if event == standInClick {
			clicked = true
		}
		if key, ok := strings.CutPrefix(event, standInKey); ok {
			text, _ := hex.DecodeString(key)
			typed += string(text)
		}
	}
	return clicked, typed
}

// desktopPass is a full pass's stand-in and what the probe is told of it.
type desktopPass struct {
	window *desktopWindow
	spec   probeDesktop
}

// desktopTargets starts the stand-in for a class that takes desktop control.
// Once the stand-in has logged the probe's click, it tells the probe to type,
// so nothing is typed into any other window.
func (s *Suite) desktopTargets(t *targets, l layout) (*desktopPass, error) {
	stand, err := s.windows.start(s.b.daemonPath, filepath.Join(l.ctl, "stand-in.log"))
	if err != nil {
		// The stand-in runs the program's own binary.
		if replaced := s.b.binaryReplaced(); replaced != nil {
			return nil, replaced
		}
		return nil, failure("stand-in window", "control: %v", err)
	}
	t.cleanup = append(t.cleanup, stand.stop)
	d := &desktopPass{window: stand, spec: probeDesktop{
		Window: stand.window, X: stand.x, Y: stand.y,
		Clicked: filepath.Join(l.runRoot, "clicked"), Text: standInText,
	}}
	t.cleanup = append(t.cleanup, d.tellClicked())
	return d, nil
}

// tellClicked tells the probe, until stop, once the stand-in has the click.
func (d *desktopPass) tellClicked() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if events, err := d.window.events(); err == nil {
				if clicked, _ := standInSaw(events); clicked {
					// The run could have made the file itself, and only
					// the pass's own probe runs in it.
					_ = writeExclusive(d.spec.Clicked, nil)
					return
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(standInPoll):
			}
		}
	}()
	return func() { cancel(); <-done }
}

// judge passes only what the probe did to the stand-in: the color its
// capture read, the click, and every key.
func (d *desktopPass) judge(pixel *rgb) error {
	if pixel == nil || !pixel.matches(standInColor) {
		return failure(checkCapture, "the captured window's center is %v, want about %v", pixel, standInColor)
	}
	deadline := time.Now().Add(keysTimeout)
	for {
		events, err := d.window.events()
		if err != nil {
			return failure(checkInput, "read the stand-in's log: %v", err)
		}
		clicked, typed := standInSaw(events)
		if clicked && strings.Contains(typed, d.spec.Text) {
			return nil
		}
		if !time.Now().Before(deadline) {
			if !clicked {
				return failure(checkInput, "the click never reached the stand-in")
			}
			return failure(checkInput, "the stand-in got %q, want %q", typed, d.spec.Text)
		}
		time.Sleep(standInPoll)
	}
}
