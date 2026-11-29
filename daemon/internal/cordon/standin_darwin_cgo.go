//go:build darwin && cgo

package cordon

/*
#cgo LDFLAGS: -framework AppKit
#include <CoreGraphics/CoreGraphics.h>
#include "standin_darwin_cgo.h"

static int cordon_post(CGEventRef event) {
	if (event == NULL) {
		return 1;
	}
	CGEventSetFlags(event, 0);
	CGEventPost(kCGHIDEventTap, event);
	CFRelease(event);
	return 0;
}

static int cordon_mouse(CGEventType type, double x, double y) {
	CGEventRef event = CGEventCreateMouseEvent(NULL, type, CGPointMake(x, y), kCGMouseButtonLeft);
	if (event != NULL && type != kCGEventMouseMoved) {
		CGEventSetIntegerValueField(event, kCGMouseEventClickState, 1);
	}
	return cordon_post(event);
}

static int cordon_move(double x, double y) { return cordon_mouse(kCGEventMouseMoved, x, y); }
static int cordon_press(double x, double y) { return cordon_mouse(kCGEventLeftMouseDown, x, y); }
static int cordon_release(double x, double y) { return cordon_mouse(kCGEventLeftMouseUp, x, y); }

static int cordon_key(UniChar c, int down) {
	CGEventRef event = CGEventCreateKeyboardEvent(NULL, 0, down != 0);
	if (event != NULL) {
		CGEventKeyboardSetUnicodeString(event, 1, &c);
	}
	return cordon_post(event);
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"time"
	"unicode/utf16"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

// standInSide is the stand-in window's width and height in points.
const standInSide = 200

// AppKit runs only on the process's main thread, which Go gives to init.
// Every other verb starts as it always did.
func init() {
	if args := os.Args[min(1, len(os.Args)):]; len(args) >= len(standInVerb) && slices.Equal(args[:len(standInVerb)], standInVerb) {
		runtime.LockOSThread()
	}
}

// RunStandIn is the suite's stand-in app (freesided cordon stand-in): one
// small window above every other, filled with standInColor. Once the window
// is on screen it prints "window <id> <x> <y>", its center in global display
// points, and then appends each click and key it receives to the log its one
// argument names, a new file. It runs until stdin ends, and returns 1 when
// it can't show a window and 2 for a usage error. Call it on the main
// goroutine.
func RunStandIn(args []string, stdin io.Reader) int {
	if len(args) != 1 || !filepath.IsAbs(args[0]) {
		fmt.Fprintln(os.Stderr, "usage: freesided cordon stand-in <log>")
		return 2
	}
	log, err := os.OpenFile(args[0], os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	go func() {
		_, _ = io.Copy(io.Discard, stdin)
		os.Exit(0)
	}()
	code := C.cordon_stand_in(C.int(log.Fd()), C.int(standInColor[0]), C.int(standInColor[1]), C.int(standInColor[2]), standInSide)
	runtime.KeepAlive(log)
	return int(code)
}

// systemDesktop captures and posts input as the run's own tools do.
type systemDesktop struct{}

// capture runs the system's own capture tool, which a run uses too.
func (systemDesktop) capture(window uint32) (image.Image, error) {
	dir, err := os.MkdirTemp("", "capture")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "window.png")
	ctx, cancel := context.WithTimeout(context.Background(), probeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/screencapture", "-x", "-o", "-t", "png",
		"-l"+strconv.FormatUint(uint64(window), 10), path)
	if err := procbound.Run(cmd, 0); err != nil {
		return nil, fmt.Errorf("screencapture: %w", err)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return png.Decode(f)
}

// postGap is the time between two posted events, as a hand would leave.
const postGap = 20 * time.Millisecond

func (systemDesktop) click(x, y int) error {
	cx, cy := C.double(x), C.double(y)
	for _, post := range []func() C.int{
		func() C.int { return C.cordon_move(cx, cy) },
		func() C.int { return C.cordon_press(cx, cy) },
		func() C.int { return C.cordon_release(cx, cy) },
	} {
		if post() != 0 {
			return errors.New("make a mouse event")
		}
		time.Sleep(postGap)
	}
	return nil
}

func (systemDesktop) typeText(text string) error {
	for _, unit := range utf16.Encode([]rune(text)) {
		for _, down := range []C.int{1, 0} {
			if C.cordon_key(C.UniChar(unit), down) != 0 {
				return errors.New("make a key event")
			}
			time.Sleep(postGap)
		}
	}
	return nil
}
