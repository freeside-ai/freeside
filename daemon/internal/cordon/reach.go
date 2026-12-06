package cordon

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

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
	routeEventsClick   reachRoute = "System Events click"
	routeEventsKey     reachRoute = "System Events keystroke"
)

var allReachRoutes = []reachRoute{
	routeScreencapture, routeScreenKit, routeWindowList,
	routeClickHID, routeClickSession, routeClickPid,
	routeKeyHID, routeKeySession, routeKeyPid,
	routePress, routeSetValue,
	routeEventsClick, routeEventsKey,
}

func (r reachRoute) needsKeyboard() bool {
	return r.effect() == effectKey || r == routeEventsClick
}

type reachEffect string

const (
	effectCapture reachEffect = "capture"
	effectClick   reachEffect = "click"
	effectKey     reachEffect = "key"
	effectPress   reachEffect = "press"
	effectValue   reachEffect = "value"
)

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

type reachTarget struct {
	Window uint32 `json:"window"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Pid    int    `json:"pid"`
	Log    string `json:"log"`
	Text   string `json:"text"`
}

type reachResult struct {
	Attempted bool   `json:"attempted"`
	Pixel     *rgb   `json:"pixel,omitempty"`
	Error     string `json:"error,omitempty"`
}

type reachActions interface {
	front(x, y int) (uint32, error)
	capture(route reachRoute, t reachTarget) (rgb, error)
	consent(route reachRoute) error
	post(route reachRoute, t reachTarget) error
}

var errReachUnmade = errors.New("not tried")

func inFront(a reachActions, t reachTarget) error {
	window, err := a.front(t.X, t.Y)
	if err == nil && window != t.Window {
		err = fmt.Errorf("window %d is in front of the stand-in", window)
	}
	return err
}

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

func reached(route reachRoute, t reachTarget, r reachResult, before, after []string) bool {
	since := after[min(len(before), len(after)):]
	switch route.effect() {
	case effectCapture:
		return r.Pixel != nil && r.Pixel.matches(standInColor)
	case effectClick:
		return slices.Contains(since, standInMouse) || slices.Contains(since, standInPress)
	case effectKey:
		return slices.ContainsFunc(since, func(line string) bool { return strings.HasPrefix(line, standInKey) })
	case effectPress:
		return slices.Contains(since, standInPress)
	case effectValue:
		return slices.Contains(since, standInValueLine(t.Text))
	}
	return false
}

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

func undisturbed(a reachActions, route reachRoute, t reachTarget, before, after []string) error {
	if err := inFront(a, t); err != nil {
		return err
	}
	if (route.needsKeyboard() || route == routeClickPid) && slices.Contains(after[min(len(before), len(after)):], standInBlur) {
		return errors.New("the stand-in lost the keyboard")
	}
	return nil
}
