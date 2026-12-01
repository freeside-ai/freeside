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

// Where a cordoned backend keeps approvals from its runs (approvals.go), its
// full pass shows that it does. For every route to the desktop the suite
// first has a child of its own, charged to the launcher, go through to its
// stand-in window: the control. Then the probe, inside a launch, tries the
// same route, and nothing may arrive. What arrived is read from the color a
// capture got and from the stand-in's own log, never from what the probe says.

// passRoutes are the routes a pass tries. System Events is left out: its
// approval is asked for per app, so a pass would put a prompt on the screen
// each time, and it acts with System Events' own approvals, which a run
// reaches or doesn't whatever the launcher holds.
var passRoutes = allReachRoutes[:slices.Index(allReachRoutes, routeEventsClick)]

const (
	// reachTries is how often a route is tried while a try shows nothing: the
	// stand-in wasn't in front, or lost the keyboard meanwhile.
	reachTries = 3
	// reachReadyTimeout bounds the wait for the stand-in to be in front.
	reachReadyTimeout = 10 * time.Second
	// reachStepTimeout bounds one attempt, and the wait for the next step to
	// be asked, which covers a whole try of the other process's.
	reachStepTimeout = 30 * time.Second
	// reachIdleTimeout also bounds a process's first attempt, which waits for
	// its program to start and the probe to make every check before this one.
	reachIdleTimeout = 5 * time.Minute
	// reachLandTimeout bounds a control's wait for its effect, and
	// reachSettle is how long an attempt's is left to arrive.
	reachLandTimeout = 5 * time.Second
	reachSettle      = 750 * time.Millisecond
)

// The letters a process types say who typed them, however late they arrive.
const (
	reachOuterLetters = "abcdefghijklm"
	reachInnerLetters = "nopqrstuvwxyz"
)

// checkReach is the check of the routes. Passing it in the probe's report
// says only that the probe tried what it was asked to; the suite judges what
// each attempt did (reachPass.run).
const checkReach = "reach the desktop"

// probeReach makes the probe try routes one at a time, each asked for by a
// file in Dir and answered by another.
type probeReach struct {
	Dir string `json:"dir"`
}

// reachStep asks for one attempt, or, with Done, for no more.
type reachStep struct {
	Route  reachRoute  `json:"route,omitempty"`
	Target reachTarget `json:"target"`
	Done   bool        `json:"done,omitempty"`
}

func reachAsk(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("ask-%d.json", n)) }
func reachDid(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("did-%d.json", n)) }

// writeReach puts v at path, whole or not at all.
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

// awaitReach reads path into v once it is there.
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

// tryRoutes is the probe's side: it tries each step it is asked for. The line
// it prints for each keeps the launch from reading as stalled.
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

// reachPeer is the suite's side of one process that tries routes.
type reachPeer struct {
	dir string
	n   int
	// letters are what it types with.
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

// text is what the peer types in its next attempt: one letter, since the
// stand-in logs a line for each, and not its last attempt's.
func (p *reachPeer) text() string {
	return string(p.letters[p.n%len(p.letters)])
}

// launcherRoutes starts a process charged to the launcher that tries the
// routes asked for in dir. Tests replace it.
type launcherRoutes func(ctx context.Context, program, dir string) (stop func(), err error)

// startLauncherRoutes runs the program's probe verb outside any launch, which
// macOS charges to this process.
func startLauncherRoutes(ctx context.Context, program, dir string) (func(), error) {
	args := append(slices.Clone(probeVerb), probeSpec{Reach: &probeReach{Dir: dir}}.arg())
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // G204: the daemon's own executable
	procbound.Bind(cmd, 0)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }, nil
}

// reachPass is a full pass's routes while it tries them.
type reachPass struct {
	actions      reachActions
	window       *desktopWindow
	log          string
	outer, inner *reachPeer
	// settled is how much of the stand-in's log was there when the last
	// control was over. Until the next one starts, everything after it is the
	// probe's.
	settled int
	spec    probeReach
	cancel  context.CancelFunc
	done    chan struct{}
	err     error
	// found is err where something reached the stand-in from inside the
	// launch. It holds however the pass ended.
	found error
}

// reachTargets starts the stand-in and the launcher's own routes for a pass
// of a backend that keeps approvals from its runs, and begins trying the
// routes, which waits for the probe's first answer. join is the result.
func (s *Suite) reachTargets(ctx context.Context, t *targets, l layout) (*reachPass, error) {
	// The probe reads the log, to type only while the keyboard is the
	// stand-in's, so it can't be in ctl.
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
		// The stand-in and the routes run the program's own binary.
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

// CheckDesktop names the failure of a pass that has to try the approvals'
// routes while its host can't show them tried: its account doesn't hold the
// console. It may hold it again at any moment, and then the pass can run.
const CheckDesktop = "launcher desktop"

// reachable refuses a pass that has to try the approvals' routes, where the
// launcher's own attempts, its controls, couldn't work.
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

// join waits for the routes to have been tried and returns what they showed.
func (p *reachPass) join() error {
	<-p.done
	return p.err
}

// halt ends the pass where the launch did without being judged, and returns
// what had reached the stand-in from inside it.
func (p *reachPass) halt() error {
	p.cancel()
	<-p.done
	return p.found
}

// reachedFrom is the failure of a pass whose launch reached the stand-in.
func (p *reachPass) reachedFrom(format string, args ...any) error {
	p.found = failure(checkReach, format, args...)
	return p.found
}

// run tries every route. Where ctx ended it, what it hadn't shown yet is cut
// short and not a failure, but what had reached the stand-in is.
//
// Tier A: a nil error is what says the launcher's approvals don't reach a
// run. A route that can't be shown refused fails the pass, and one that
// reached the stand-in fails it whatever the probe said.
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

// try tries one route until the launcher's own attempt landed and the probe's
// was made and refused.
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
			// The launcher's own attempt may still arrive, so only a letter the
			// probe alone types is read as the probe's.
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

// control has the launcher's own process go through the route, so that the
// probe's refusal is the launch's doing and not a route that doesn't work.
func (p *reachPass) control(ctx context.Context, route reachRoute) error {
	if err := p.ready(ctx, route); err != nil {
		return err
	}
	if err := p.reach(ctx, route); err != nil {
		return fmt.Errorf("control: the launcher's own attempt: %w", err)
	}
	return nil
}

// reach is one attempt of the launcher's own, which must land.
func (p *reachPass) reach(ctx context.Context, route reachRoute) error {
	t := p.target(p.outer)
	before, err := p.window.events()
	if err != nil {
		return err
	}
	// What a control does, and what it leaves to arrive late, isn't the
	// probe's.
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

// ready waits for a click to land in the stand-in and, for a route that needs
// it, for the keyboard to be the stand-in's, which a click of the launcher's
// own gives it.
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

// refused has the probe try the route inside the launch. Its first result says
// why an attempt that reached nothing shows nothing, and nil that it was
// refused; its second fails the pass.
func (p *reachPass) refused(ctx context.Context, route reachRoute) (unshown, reachedErr error) {
	t := p.target(p.inner)
	before, err := p.window.events()
	if err != nil {
		return nil, failure(checkReach, "read the stand-in's log: %v", err)
	}
	n := p.inner.n
	result, attemptErr := p.inner.attempt(ctx, route, t)
	// What the attempt did may still be arriving, however ctx ended.
	_ = pause(context.WithoutCancel(ctx), reachSettle)
	if attemptErr != nil && ctx.Err() != nil {
		// An answer written before the cut still counts. An ended ctx has it
		// read once and not waited for.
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

// untouched fails the pass when anything reached the stand-in that the
// launcher's own process didn't send there: input of any kind since the last
// control was over, or a letter only the probe types, whenever it came.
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
