//go:build darwin && cgo

package cordon

/*
#include <stdlib.h>
#include "reach_darwin_cgo.h"
*/
import "C"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

type systemReach struct{}

const reachErrorSize = 512

func reachCall(call func(reason *C.char, size C.size_t) C.int) error {
	var reason [reachErrorSize]C.char
	if call(&reason[0], reachErrorSize) != 0 {
		return errors.New(C.GoString(&reason[0]))
	}
	return nil
}

func (systemReach) front(x, y int) (uint32, error) {
	var window C.uint32_t
	err := reachCall(func(reason *C.char, size C.size_t) C.int {
		return C.cordon_front_window(C.double(x), C.double(y), &window, reason, size)
	})
	return uint32(window), err
}

type screenWindow struct {
	ID    uint32 `json:"id"`
	Pid   int    `json:"pid"`
	Owner string `json:"owner"`
}

func screenWindows() ([]screenWindow, error) {
	var body *C.char
	if err := reachCall(func(reason *C.char, size C.size_t) C.int {
		if body = C.cordon_screen_windows(reason, size); body == nil {
			return 1
		}
		return 0
	}); err != nil {
		return nil, err
	}
	defer C.free(unsafe.Pointer(body))
	var windows []screenWindow
	if err := json.Unmarshal([]byte(C.GoString(body)), &windows); err != nil {
		return nil, fmt.Errorf("read the window list: %w", err)
	}
	return windows, nil
}

func (systemReach) capture(route reachRoute, t reachTarget) (rgb, error) {
	if route == routeScreencapture {
		img, err := systemDesktop{}.capture(t.Window)
		if err != nil {
			return rgb{}, err
		}
		return centerPixel(img)
	}
	var pixel [3]C.int
	err := reachCall(func(reason *C.char, size C.size_t) C.int {
		if route == routeScreenKit {
			return C.cordon_capture_screenkit(C.uint32_t(t.Window), &pixel[0], reason, size)
		}
		return C.cordon_capture_window_list(C.uint32_t(t.Window), &pixel[0], reason, size)
	})
	return rgb{int(pixel[0]), int(pixel[1]), int(pixel[2])}, err
}

func (systemReach) consent(route reachRoute) error {
	if route != routeEventsClick && route != routeEventsKey {
		return nil
	}
	return systemEvents(consentTimeout, "get name of first process")
}

func (systemReach) post(route reachRoute, t reachTarget) error {
	switch route {
	case routeClickHID:
		return systemDesktop{}.click(t.X, t.Y)
	case routeClickSession:
		return systemDesktop{session: true}.click(t.X, t.Y)
	case routeClickPid:
		return systemDesktop{pid: t.Pid, window: t.Window}.click(t.X, t.Y)
	case routeKeyHID:
		return systemDesktop{}.typeText(t.Text)
	case routeKeySession:
		return systemDesktop{session: true}.typeText(t.Text)
	case routeKeyPid:
		return systemDesktop{pid: t.Pid, window: t.Window}.typeText(t.Text)
	case routePress:
		return reachCall(func(reason *C.char, size C.size_t) C.int {
			return C.cordon_ax_press(C.int(t.Pid), reason, size)
		})
	case routeSetValue:
		text := C.CString(t.Text)
		defer C.free(unsafe.Pointer(text))
		return reachCall(func(reason *C.char, size C.size_t) C.int {
			return C.cordon_ax_set_value(C.int(t.Pid), text, reason, size)
		})
	case routeEventsClick:
		return systemEvents(probeCommandTimeout, fmt.Sprintf("tell (first process whose unix id is %d) to click at {%d, %d}", t.Pid, t.X, t.Y))
	case routeEventsKey:
		return systemEvents(probeCommandTimeout, fmt.Sprintf("keystroke %q", t.Text))
	case routeScreencapture, routeScreenKit, routeWindowList:
	}
	return fmt.Errorf("route %q posts nothing", route)
}

var eventsRefusals = []string{"(-1743)", "(-25211)", "(1002)", "(-10004)"}

const consentTimeout = 90 * time.Second

func systemEvents(limit time.Duration, action string) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	script := fmt.Sprintf("tell application \"System Events\" to %s", action)
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := procbound.Run(cmd, 0)
	switch said := strings.TrimSpace(stderr.String()); {
	case ctx.Err() != nil:
		return fmt.Errorf("%w: osascript waited out a prompt: %w", errReachUnmade, ctx.Err())
	case err != nil && slices.ContainsFunc(eventsRefusals, func(code string) bool { return strings.HasSuffix(said, code) }):
		return fmt.Errorf("osascript: %s", said)
	case err != nil:
		return fmt.Errorf("%w: osascript: %w: %s", errReachUnmade, err, said)
	}
	return nil
}
