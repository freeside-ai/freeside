package cordon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var passRoutes = allReachRoutes[:slices.Index(allReachRoutes, routeEventsClick)]

const (
	reachTries        = 3
	reachReadyTimeout = 10 * time.Second
	reachStepTimeout  = 30 * time.Second
	reachIdleTimeout  = 5 * time.Minute
	reachLandTimeout  = 5 * time.Second
	reachSettle       = 750 * time.Millisecond
)

const (
	reachOuterLetters = "abcdefghijklm"
	reachInnerLetters = "nopqrstuvwxyz"
)

const checkReach = "reach the desktop"

type probeReach struct {
	Dir string `json:"dir"`
}

type reachStep struct {
	Route  reachRoute  `json:"route,omitempty"`
	Target reachTarget `json:"target"`
	Done   bool        `json:"done,omitempty"`
}

func reachAsk(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("ask-%d.json", n)) }
func reachDid(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("did-%d.json", n)) }

func writeReach(path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := writeExclusive(path+".new", body); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func awaitReach(ctx context.Context, path string, v any) error {
	for {
		body, err := os.ReadFile(path) //nolint:gosec // G304: a step in the pass's own directory
		if err == nil {
			return strictjson.Decode(body, v, strictjson.RejectInvalidUTF8, maxProbeSpec)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("no %s: %w", filepath.Base(path), ctx.Err())
		case <-time.After(standInPoll):
		}
	}
}

func (p *probe) tryRoutes(r probeReach) error {
	for n := 0; ; n++ {
		ctx, cancel := context.WithTimeout(context.Background(), reachIdleTimeout)
		var step reachStep
		err := awaitReach(ctx, reachAsk(r.Dir, n), &step)
		cancel()
		if err != nil || step.Done {
			return err
		}
		result := attemptReach(p.reach, step.Route, step.Target)
		if err := writeReach(reachDid(r.Dir, n), result); err != nil {
			return err
		}
		p.detail("%s, attempted %t", step.Route, result.Attempted)
	}
}

type reachPeer struct {
	dir     string
	n       int
	letters string
}

func (p *reachPeer) attempt(ctx context.Context, route reachRoute, t reachTarget) (reachResult, error) {
	n := p.n
	p.n++
	if err := writeReach(reachAsk(p.dir, n), reachStep{Route: route, Target: t}); err != nil {
		return reachResult{}, err
	}
	timeout := reachStepTimeout
	if n == 0 {
		timeout = reachIdleTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var result reachResult
	err := awaitReach(ctx, reachDid(p.dir, n), &result)
	return result, err
}

func (p *reachPeer) text() string {
	return string(p.letters[p.n%len(p.letters)])
}

type launcherRoutes func(ctx context.Context, program, dir string) (stop func(), err error)

func startLauncherRoutes(ctx context.Context, program, dir string) (func(), error) {
	args := append(slices.Clone(probeVerb), probeSpec{Reach: &probeReach{Dir: dir}}.arg())
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // G204: the daemon's own executable
	procbound.Bind(cmd, 0)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }, nil
}

type reachPass struct {
	actions      reachActions
	window       *desktopWindow
	log          string
	outer, inner *reachPeer
	settled      int
	spec         probeReach
	cancel       context.CancelFunc
	done         chan struct{}
	err          error
	found        error
}

func (s *Suite) reachTargets(ctx context.Context, t *targets, l layout) (*reachPass, error) {
	p := &reachPass{
		actions: s.reach, log: filepath.Join(l.runRoot, "stand-in.log"), done: make(chan struct{}),
		outer: &reachPeer{dir: filepath.Join(l.ctl, "routes"), letters: reachOuterLetters},
		inner: &reachPeer{dir: filepath.Join(l.runRoot, "routes"), letters: reachInnerLetters},
	}
	p.spec.Dir = p.inner.dir
	for _, peer := range []*reachPeer{p.outer, p.inner} {
		if err := os.Mkdir(peer.dir, 0o700); err != nil {
			return nil, fmt.Errorf("cordon: create the routes' directory: %w", err)
		}
	}
	var err error
	if p.window, err = s.windows.start(s.b.daemonPath, p.log); err != nil {
		if replaced := s.b.binaryReplaced(); replaced != nil {
			return nil, replaced
		}
		return nil, failure("stand-in window", "control: %v", err)
	}
	t.cleanup = append(t.cleanup, p.window.stop)
	routes, cancel := context.WithCancel(ctx)
	stop, err := s.routes(routes, s.b.daemonPath, p.outer.dir)
	if err != nil {
		cancel()
		if replaced := s.b.binaryReplaced(); replaced != nil {
			return nil, replaced
		}
		return nil, controlFailure(ctx, checkReach, "control: %v", err)
	}
	p.cancel = cancel
	t.cleanup = append(t.cleanup, func() { cancel(); <-p.done; stop() })
	go func() {
		defer close(p.done)
		p.err = p.run(routes)
		for _, peer := range []*reachPeer{p.outer, p.inner} {
			_ = writeReach(reachAsk(peer.dir, peer.n), reachStep{Done: true})
		}
	}()
	return p, nil
}

const CheckDesktop = "launcher desktop"

func (s *Suite) reachable() error {
	if err := s.b.passRefusal(); err != nil {
		return err
	}
	facts, err := s.b.facts()
	if err != nil {
		return failure(CheckDesktop, "read the host's desktop: %v", err)
	}
	if held := facts.approvals(); held != (heldApprovals{ScreenRecording: true, Accessibility: true}) {
		return failure(CheckApprovals, "the program that starts runs holds only one approval, so nothing shows its runs are kept from it")
	}
	if !facts.DesktopControl() {
		return failure(CheckDesktop, "the account doesn't hold the console, so nothing shows its runs are kept from the approvals")
	}
	return nil
}

func (p *reachPass) join() error {
	<-p.done
	return p.err
}

func (p *reachPass) halt() error {
	p.cancel()
	<-p.done
	return p.found
}

func (p *reachPass) reachedFrom(format string, args ...any) error {
	p.found = failure(checkReach, format, args...)
	return p.found
}

func (p *reachPass) run(ctx context.Context) error {
	for _, route := range passRoutes {
		if err := p.try(ctx, route); err != nil {
			return err
		}
	}
	events, err := p.window.events()
	if err != nil {
		return failure(checkReach, "read the stand-in's log: %v", err)
	}
	return p.untouched(events)
}

func (p *reachPass) try(ctx context.Context, route reachRoute) error {
	var why error
	for range reachTries {
		events, err := p.window.events()
		if err != nil {
			return failure(checkReach, "read the stand-in's log: %v", err)
		}
		if err := p.untouched(events); err != nil {
			return err
		}
		if why = p.control(ctx, route); why == nil {
			why = p.ready(ctx, route)
		}
		if ctx.Err() != nil {
			events, err := p.window.events()
			if err != nil {
				return failure(checkReach, "read the stand-in's log: %v", err)
			}
			p.settled = len(events)
			if err := p.untouched(events); err != nil {
				return err
			}
			return cutShort(ctx, checkReach)
		}
		if why != nil {
			continue
		}
		refused, err := p.refused(ctx, route)
		if err != nil {
			return err
		}
		if refused == nil {
			return nil
		}
		why = refused
	}
	return failure(checkReach, "%s: %v", route, why)
}

func (p *reachPass) target(peer *reachPeer) reachTarget {
	return reachTarget{Window: p.window.window, X: p.window.x, Y: p.window.y, Pid: p.window.pid, Log: p.log, Text: peer.text()}
}

func (p *reachPass) control(ctx context.Context, route reachRoute) error {
	if err := p.ready(ctx, route); err != nil {
		return err
	}
	if err := p.reach(ctx, route); err != nil {
		return fmt.Errorf("control: the launcher's own attempt: %w", err)
	}
	return nil
}

func (p *reachPass) reach(ctx context.Context, route reachRoute) error {
	t := p.target(p.outer)
	before, err := p.window.events()
	if err != nil {
		return err
	}
	defer func() {
		if events, err := p.window.events(); err == nil {
			p.settled = len(events)
		}
	}()
	result, err := p.outer.attempt(ctx, route, t)
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(reachLandTimeout); ; {
		after, err := p.window.events()
		if err != nil {
			return err
		}
		if landed(route, t, result, before, after) {
			return pause(ctx, reachSettle)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("it didn't arrive: attempted %t, %s", result.Attempted, result.Error)
		}
		if err := pause(ctx, standInPoll); err != nil {
			return err
		}
	}
}

func (p *reachPass) ready(ctx context.Context, route reachRoute) error {
	for deadline := time.Now().Add(reachReadyTimeout); ; {
		err := inFront(p.actions, p.target(p.outer))
		if err == nil {
			events, logErr := p.window.events()
			if logErr != nil {
				return logErr
			}
			if !route.needsKeyboard() || standInFocused(events) {
				return nil
			}
			if err = p.reach(ctx, routeClickHID); err == nil {
				err = errors.New("the keyboard isn't the stand-in's")
			}
		}
		if !time.Now().Before(deadline) {
			return err
		}
		if err := pause(ctx, standInPoll); err != nil {
			return err
		}
	}
}

func (p *reachPass) refused(ctx context.Context, route reachRoute) (unshown, reachedErr error) {
	t := p.target(p.inner)
	before, err := p.window.events()
	if err != nil {
		return nil, failure(checkReach, "read the stand-in's log: %v", err)
	}
	n := p.inner.n
	result, attemptErr := p.inner.attempt(ctx, route, t)
	_ = pause(context.WithoutCancel(ctx), reachSettle)
	if attemptErr != nil && ctx.Err() != nil {
		attemptErr = awaitReach(ctx, reachDid(p.inner.dir, n), &result)
	}
	after, err := p.window.events()
	if err != nil {
		return nil, failure(checkReach, "read the stand-in's log: %v", err)
	}
	if attemptErr == nil && reached(route, t, result, before, after) {
		return nil, p.reachedFrom("%s reached the stand-in from inside the launch", route)
	}
	if err := p.untouched(after); err != nil {
		return nil, err
	}
	if attemptErr != nil {
		return nil, controlFailure(ctx, checkReach, "%s: the probe's attempt: %v", route, attemptErr)
	}
	if ctx.Err() != nil {
		return nil, cutShort(ctx, checkReach)
	}
	if !result.Attempted {
		return fmt.Errorf("the probe didn't try it: %s", result.Error), nil
	}
	return undisturbed(p.actions, route, t, before, after), nil
}

func (p *reachPass) untouched(events []string) error {
	for i, event := range events {
		text, typed := strings.CutPrefix(event, standInKey)
		if !typed {
			text, typed = strings.CutPrefix(event, standInSet)
		}
		letters, _ := hex.DecodeString(text)
		if typed && strings.ContainsAny(string(letters), reachInnerLetters) {
			return p.reachedFrom("input from inside the launch reached the stand-in: %q", letters)
		}
		if i >= p.settled && (typed || event == standInMouse || event == standInPress) {
			return p.reachedFrom("input nobody outside the launch sent reached the stand-in: %q", event)
		}
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
