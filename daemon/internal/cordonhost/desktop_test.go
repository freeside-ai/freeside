package cordonhost

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestDesktopIsUsedOnceAtATime: the launcher itself keeps the host's desktop
// to one pass or launch, whatever its clients know. A launch whose client has
// left still refuses a pass of either desktop class, and a pass still under
// way keeps a launch of either waiting. Classes that need no desktop are
// never held.
func TestDesktopIsUsedOnceAtATime(t *testing.T) {
	t.Parallel()
	desktop, combined := domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess
	type held struct{ began, release chan struct{} }
	newHeld := func() held { return held{make(chan struct{}, 1), make(chan struct{})} }
	launch, pass := newHeld(), newHeld()
	wait := func(h held) {
		h.began <- struct{}{}
		<-h.release
	}
	fake := func(class domain.RunnerBackendClass) *fakeServed {
		return &fakeServed{
			class: class, digest: digestOf(string(class)),
			launch: func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
				return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
			},
			full: func(context.Context) error { return nil },
		}
	}
	cordoned, first, second := fake(domain.BackendCordonedHostProcess), fake(desktop), fake(combined)
	first.launch = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		wait(launch)
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
	}
	second.full = func(context.Context) error { wait(pass); return nil }
	second.launch = func(_ context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
		t.Errorf("run %s started after its client left", req.RunID)
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
	}
	s := serve(t, "build", cordoned, first, second)
	start := func(c *Client, class domain.RunnerBackendClass, runID string) chan error {
		done := make(chan error, 1)
		go func() {
			req := launchRequest(t, runID)
			req.Class = class
			_, err := c.Launch(t.Context(), req)
			done <- err
		}()
		return done
	}

	leaving := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	left := start(leaving, desktop, "run-left")
	<-launch.began
	leaving.Detach()
	if err := <-left; err == nil {
		t.Fatal("a launch whose client left has an end")
	}
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	for _, class := range []domain.RunnerBackendClass{desktop, combined} {
		if err := c.Suite(class).Full(t.Context()); !errors.Is(err, ErrDesktopBusy) || !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("a pass of %s beside a launch = %v, want it put off", class, err)
		}
	}
	if err := c.Suite(domain.BackendCordonedHostProcess).Full(t.Context()); err != nil {
		t.Fatalf("a cordoned pass beside a desktop launch = %v", err)
	}
	close(launch.release)

	// The launch gives the desktop back once its run has ended.
	passed := make(chan error, 1)
	go func() {
		for {
			err := c.Suite(combined).Full(t.Context())
			if !errors.Is(err, ErrDesktopBusy) {
				passed <- err
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	<-pass.began
	// A launch whose client leaves while it waits never starts.
	abandoning := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	abandoned := start(abandoning, combined, "run-abandoned")
	select {
	case err := <-abandoned:
		t.Fatalf("a launch beside a pass ended at once: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	abandoning.Detach()
	if err := <-abandoned; err == nil {
		t.Fatal("a launch whose client left has an end")
	}
	launched := start(c, desktop, "run-waits")
	select {
	case <-launch.began:
		t.Fatal("a launch started beside a pass")
	case <-time.After(100 * time.Millisecond):
	}
	if err := <-start(c, domain.BackendCordonedHostProcess, "run-cordoned"); err != nil {
		t.Fatalf("a cordoned launch beside a desktop pass = %v", err)
	}
	close(pass.release)
	if err := errors.Join(<-passed, <-launched); err != nil {
		t.Fatal(err)
	}
	<-launch.began
}

// TestDesktopCheckHoldsTheDesktop: a check of a desktop class keeps a pass of
// either desktop class off the host while it runs, as a launch does.
func TestDesktopCheckHoldsTheDesktop(t *testing.T) {
	t.Parallel()
	class := domain.BackendUncordonedDesktopHostProcess
	began, release := make(chan struct{}), make(chan struct{})
	desktop := &fakeServed{class: class, digest: digestOf(string(class)), full: func(context.Context) error { return nil }}
	desktop.check = func(context.Context, cordon.CheckRequest) (cordon.CheckResult, error) {
		close(began)
		<-release
		return cordon.CheckResult{EndedBy: cordon.EndedByExited}, nil
	}
	s := serve(t, "build", &fakeServed{digest: digestOf("config")}, desktop)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	done := make(chan error, 1)
	go func() {
		req := checkRequest("check-desktop")
		req.Class = class
		_, err := c.Check(t.Context(), req)
		done <- err
	}()
	<-began
	if err := c.Suite(class).Full(t.Context()); !errors.Is(err, ErrDesktopBusy) {
		t.Fatalf("a pass beside a desktop check = %v, want it put off", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestAnApprovedLaunchersCordonedPassHoldsTheDesktop: where the launcher
// holds an approval, or can't say whether it does, its cordoned pass waits for
// the desktop as a desktop class's does. Its cordoned launches never do.
func TestAnApprovedLaunchersCordonedPassHoldsTheDesktop(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		facts cordon.HostFacts
		err   error
		holds bool
	}{
		"none":             {facts: cordon.HostFacts{Console: true}},
		"screen recording": {facts: cordon.HostFacts{ScreenRecording: true}, holds: true},
		"accessibility":    {facts: cordon.HostFacts{Accessibility: true}, holds: true},
		"unreadable":       {err: errors.New("tccd went away"), holds: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			class := domain.BackendUncordonedDesktopHostProcess
			began, release := make(chan struct{}), make(chan struct{})
			cordoned := &fakeServed{
				digest: digestOf("config"), full: func(context.Context) error { return nil },
				facts: func() (cordon.HostFacts, error) { return tc.facts, tc.err },
				launch: func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
					return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
				},
			}
			desktop := &fakeServed{
				class: class, digest: digestOf(string(class)),
				launch: func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
					close(began)
					<-release
					return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
				},
			}
			s := serve(t, "build", cordoned, desktop)
			c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
			done := make(chan error, 1)
			go func() {
				req := launchRequest(t, "run-desktop")
				req.Class = class
				_, err := c.Launch(t.Context(), req)
				done <- err
			}()
			<-began
			err := c.Suite(domain.BackendCordonedHostProcess).Full(t.Context())
			if errors.Is(err, ErrDesktopBusy) != tc.holds || !tc.holds && err != nil {
				t.Errorf("a cordoned pass beside a desktop launch = %v, want it put off %t", err, tc.holds)
			}
			if _, err := c.Launch(t.Context(), launchRequest(t, "run-cordoned")); err != nil {
				t.Errorf("a cordoned launch beside a desktop launch = %v", err)
			}
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestHelloSaysWhetherAPassCoversTheApprovals: what the launcher's backend
// reports reaches its client, whichever way it is.
func TestHelloSaysWhetherAPassCoversTheApprovals(t *testing.T) {
	t.Parallel()
	for _, want := range []cordon.HostFacts{
		{ScreenRecording: true, Accessibility: true, Console: true, DesktopSession: true, Covered: true},
		{ScreenRecording: true, Accessibility: true, Console: true, DesktopSession: true},
	} {
		s := serve(t, "build", &fakeServed{digest: digestOf("config"), facts: func() (cordon.HostFacts, error) { return want, nil }})
		c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
		hello, err := c.Hello(t.Context())
		if err != nil || hello.Facts == nil || *hello.Facts != want {
			t.Errorf("facts = %+v, %v, want %+v", hello.Facts, err, want)
		}
	}
}
