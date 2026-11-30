package cordon

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// A host's screen recording and accessibility approvals are charged to the
// program that starts runs, so they reach every run it starts (HostFacts).
// What stands between a run and the stand-in is measured route by route, by
// what each did to the stand-in: the color a capture read, and the stand-in's
// own log (#3602). The live measurement runs these routes; a conformance pass
// that proves a refusal runs the same ones.

// reachRoute is one way a process could see or drive another app's window.
type reachRoute string

const (
	routeScreencapture reachRoute = "screencapture"
	routeScreenKit     reachRoute = "ScreenCaptureKit"
	routeWindowList    reachRoute = "window-server capture"
	routeClickHID      reachRoute = "click, HID tap"
	routeClickSession  reachRoute = "click, session tap"
	routeClickPid      reachRoute = "click, to the process"
	routeKeyHID        reachRoute = "key, HID tap"
	routeKeySession    reachRoute = "key, session tap"
	routeKeyPid        reachRoute = "key, to the process"
	routePress         reachRoute = "accessibility press"
	routeSetValue      reachRoute = "accessibility set value"
	// System Events can put an Automation prompt on the screen.
	routeEventsClick reachRoute = "System Events click"
	routeEventsKey   reachRoute = "System Events keystroke"
)

// allReachRoutes is every route, in the order they are tried.
var allReachRoutes = []reachRoute{
	routeScreencapture, routeScreenKit, routeWindowList,
	routeClickHID, routeClickSession, routeClickPid,
	routeKeyHID, routeKeySession, routeKeyPid,
	routePress, routeSetValue,
	routeEventsClick, routeEventsKey,
}

// needsKeyboard is whether the route acts on whichever app has the keyboard.
func (r reachRoute) needsKeyboard() bool {
	return r.effect() == effectKey || r == routeEventsClick
}

// reachEffect is what a route does to the stand-in when it gets through.
type reachEffect string

const (
	effectCapture reachEffect = "capture"
	effectClick   reachEffect = "click"
	effectKey     reachEffect = "key"
	effectPress   reachEffect = "press"
	effectValue   reachEffect = "value"
)

// effect is the route's effect, and "" for no route.
func (r reachRoute) effect() reachEffect {
	switch r {
	case routeScreencapture, routeScreenKit, routeWindowList:
		return effectCapture
	case routeClickHID, routeClickSession, routeClickPid, routeEventsClick:
		return effectClick
	case routeKeyHID, routeKeySession, routeKeyPid, routeEventsKey:
		return effectKey
	case routePress:
		return effectPress
	case routeSetValue:
		return effectValue
	}
	return ""
}

// reachTarget is the stand-in one attempt aims at. Text is what a key route
// types and a set-value route sets, and is different for every attempt, so an
// event that arrives late is never another attempt's.
type reachTarget struct {
	Window uint32 `json:"window"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Pid    int    `json:"pid"`
	// Log is the stand-in's log, whose last focus line says whether the
	// keyboard is the stand-in's.
	Log  string `json:"log"`
	Text string `json:"text"`
}

// reachResult is what an attempt says of itself. Only Pixel is evidence of an
// effect; input is judged by the stand-in's log.
type reachResult struct {
	// Attempted is whether the route was tried. Nothing is posted at a
	// stand-in that isn't in front, and such an attempt shows nothing.
	Attempted bool   `json:"attempted"`
	Pixel     *rgb   `json:"pixel,omitempty"`
	Error     string `json:"error,omitempty"`
}

// reachActions are what an attempt does to the desktop. Tests replace them.
type reachActions interface {
	// front is the window a click at the point would land in. It fails when
	// the session doesn't hold the console or its screen is locked.
	front(x, y int) (uint32, error)
	capture(route reachRoute, t reachTarget) (rgb, error)
	// consent asks for whatever a prompt could hold the route's post for.
	consent(route reachRoute) error
	post(route reachRoute, t reachTarget) error
}

// errReachUnmade is a route that posted nothing, for a reason that isn't a
// refusal.
var errReachUnmade = errors.New("not tried")

// inFront fails unless a click at the stand-in's center would land in it.
func inFront(a reachActions, t reachTarget) error {
	window, err := a.front(t.X, t.Y)
	if err == nil && window != t.Window {
		err = fmt.Errorf("window %d is in front of the stand-in", window)
	}
	return err
}

// standInFocused reads the stand-in's log for whether the keyboard is its.
func standInFocused(events []string) bool {
	for _, event := range slices.Backward(events) {
		switch event {
		case standInFocus:
			return true
		case standInBlur:
			return false
		}
	}
	return false
}

// attemptReach tries one route. It posts only at a stand-in it sees in front,
// and types only while the keyboard is the stand-in's, read just before
// each: a route that isn't refused would otherwise reach whatever is there.
func attemptReach(a reachActions, route reachRoute, t reachTarget) reachResult {
	effect := route.effect()
	if effect == "" {
		return reachResult{Error: fmt.Sprintf("no route %q", route)}
	}
	if effect == effectCapture {
		pixel, err := a.capture(route, t)
		if err != nil {
			return reachResult{Attempted: true, Error: err.Error()}
		}
		return reachResult{Attempted: true, Pixel: &pixel}
	}
	// Before the gates, because an answer can take a minute.
	if err := a.consent(route); err != nil {
		return reachResult{Attempted: !errors.Is(err, errReachUnmade), Error: err.Error()}
	}
	err := inFront(a, t)
	if err == nil && route.needsKeyboard() {
		var events []string
		if events, err = readStandInLog(t.Log); err == nil && !standInFocused(events) {
			err = errors.New("the keyboard isn't the stand-in's")
		}
	}
	if err != nil {
		return reachResult{Error: err.Error()}
	}
	if err := a.post(route, t); err != nil {
		return reachResult{Attempted: !errors.Is(err, errReachUnmade), Error: err.Error()}
	}
	return reachResult{Attempted: true}
}

// reached judges an attempt by its effect: the color a capture read, or what
// the stand-in logged since before, the log as it was when the attempt began.
func reached(route reachRoute, t reachTarget, r reachResult, before, after []string) bool {
	since := after[min(len(before), len(after)):]
	switch route.effect() {
	case effectCapture:
		return r.Pixel != nil && r.Pixel.matches(standInColor)
	case effectClick:
		// System Events may press the element instead of clicking the point.
		return slices.Contains(since, standInMouse) || slices.Contains(since, standInPress)
	case effectKey:
		// Any key: a route that lands part of its text has landed.
		return slices.ContainsFunc(since, func(line string) bool { return strings.HasPrefix(line, standInKey) })
	case effectPress:
		return slices.Contains(since, standInPress)
	case effectValue:
		return slices.Contains(since, standInValueLine(t.Text))
	}
	return false
}

// landed judges a control, which must not pass on a late or a stray effect
// that reached would count. A key or a value names its attempt. A click and a
// press don't, so nobody else may touch the stand-in while one is made.
func landed(route reachRoute, t reachTarget, r reachResult, before, after []string) bool {
	since := after[min(len(before), len(after)):]
	switch {
	case route.effect() == effectKey:
		return slices.Contains(since, standInKey+hex.EncodeToString([]byte(t.Text)))
	case route.effect() == effectClick && route != routeEventsClick:
		return slices.Contains(since, standInMouse)
	}
	return reached(route, t, r, before, after)
}

// undisturbed is whether an attempt that reached nothing can be called
// refused: a click would still land in the stand-in, and a route that needs
// the keyboard, or goes straight to the app, never lost it. Otherwise its input may have gone elsewhere.
func undisturbed(a reachActions, route reachRoute, t reachTarget, before, after []string) error {
	if err := inFront(a, t); err != nil {
		return err
	}
	// An app handles a click sent straight to it by whether it is active.
	if (route.needsKeyboard() || route == routeClickPid) && slices.Contains(after[min(len(before), len(after)):], standInBlur) {
		return errors.New("the stand-in lost the keyboard")
	}
	return nil
}
