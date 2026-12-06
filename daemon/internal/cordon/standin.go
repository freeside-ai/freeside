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

var standInVerb = []string{"cordon", "stand-in"}

const (
	standInText        = "freeside"
	standInClick       = "click"
	standInKey         = "key "
	standInMouse       = "mouse"
	standInFocus       = "focus"
	standInBlur        = "blur"
	standInPress       = "press"
	standInSet         = "value "
	standInShowTimeout = 10 * time.Second
	clickTimeout       = 10 * time.Second
	keysTimeout        = 5 * time.Second
	standInPoll        = 50 * time.Millisecond
)

type rgb [3]int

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

func standInValueLine(text string) string { return standInSet + hex.EncodeToString([]byte(text)) }

type desktopWindow struct {
	window uint32
	x, y   int
	pid    int
	events func() ([]string, error)
	stop   func()
}

type windowHost interface {
	start(program, log string) (*desktopWindow, error)
}

type systemWindow struct{}

func (systemWindow) start(program, log string) (_ *desktopWindow, err error) {
	args := append(slices.Clone(standInVerb), log)
	cmd := exec.CommandContext(context.Background(), program, args...) //nolint:gosec // G204: the daemon's own executable
	procbound.Bind(cmd, 0)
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

func readStandInLog(path string) ([]string, error) {
	body, err := os.ReadFile(path) //nolint:gosec // G304: the stand-in's log, in the probe launch's own ctl directory
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(body), "\n")
	return lines[:len(lines)-1], nil
}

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

type desktopPass struct {
	window *desktopWindow
	spec   probeDesktop
}

func (s *Suite) desktopTargets(t *targets, l layout) (*desktopPass, error) {
	stand, err := s.windows.start(s.b.daemonPath, filepath.Join(l.ctl, "stand-in.log"))
	if err != nil {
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

func (d *desktopPass) tellClicked() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if events, err := d.window.events(); err == nil {
				if clicked, _ := standInSaw(events); clicked {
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
