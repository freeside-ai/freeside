package stage

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

// inspectRefused calls Inspect times times, letting whatever each call
// started finish, and fails unless every call answers want.
func inspectRefused(t *testing.T, d *Driver, want error, times int) {
	t.Helper()
	for i := range times {
		got, err := d.Inspect(t.Context(), testInvoke)
		if !errors.Is(err, want) {
			t.Fatalf("Inspect %d of %d = %+v, %v; want the kept refusal %v", i+1, times, got, err, want)
		}
		d.recoveries.Wait()
	}
}

// inspectRunning is one Inspect that must answer running, after which
// whatever it started has finished.
func inspectRunning(t *testing.T, d *Driver) exec.Inspection {
	t.Helper()
	got, err := d.Inspect(t.Context(), testInvoke)
	if err != nil || got.Status != exec.StatusRunning {
		t.Fatalf("Inspect = %+v, %v; want running", got, err)
	}
	d.recoveries.Wait()
	return got
}

func countAsked(authority *replacedBuildAuthority, check string) (n int) {
	for _, asked := range authority.asked {
		if asked == check {
			n++
		}
	}
	return n
}

// keepCheckRefusal leaves d answering errNotConformant from the re-check.
func keepCheckRefusal(t *testing.T, d *Driver, authority *replacedBuildAuthority) {
	t.Helper()
	authority.collect = errNotConformant
	inspectRunning(t, d)
	inspectRefused(t, d, errNotConformant, 1)
}

// keepRelaunchRefusal leaves d answering the refused relaunch. The check and
// the recovery that come first each answer running, as before any refusal.
func keepRelaunchRefusal(t *testing.T, d *Driver) {
	t.Helper()
	inspectRunning(t, d)
	inspectRunning(t, d)
	inspectRefused(t, d, domain.ErrAdmissionConfigurationMismatch, 1)
}

// TestCheckRefusalStandsUntilItsCheckPasses: after the first refusal no
// Inspect answers running while a later check runs, can't reach its
// authority, or is refused in turn (#3894). The authority is asked as often
// as before, once per two calls.
func TestCheckRefusalStandsUntilItsCheckPasses(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{}
	d, authority, _, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	keepCheckRefusal(t, d, authority)
	inspectRefused(t, d, errNotConformant, 6)
	if got := countAsked(authority, "collect"); got != 4 {
		t.Errorf("checks in 8 calls = %d, want 4", got)
	}

	authority.collect = ErrAuthorityUnavailable
	inspectRefused(t, d, errNotConformant, 4)
	// Neither does an intent that can't be loaded for now and hasn't moved.
	authority.err = ErrRecoveryRetryable
	inspectRefused(t, d, errNotConformant, 2)
	authority.err = nil
	// A check whose context ended proves nothing either way.
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	authority.collect = nil
	if _, err := d.Inspect(ended, testInvoke); !errors.Is(err, errNotConformant) {
		t.Fatalf("Inspect under an ended context = %v, want the kept refusal", err)
	}
	d.recoveries.Wait()
	inspectRefused(t, d, errNotConformant, 1)

	// That call's check passed, and the locked reconstruction that follows is
	// refused: its refusal is the one kept while its authority can't be
	// reached.
	authority.collect = domain.ErrCapabilityBelowFloor
	inspectRefused(t, d, domain.ErrCapabilityBelowFloor, 1)
	authority.collect = ErrAuthorityUnavailable
	inspectRefused(t, d, domain.ErrCapabilityBelowFloor, 2)
	if _, _, _, calls := cordon.snapshot(); calls != 0 {
		t.Fatalf("the host was asked %d times under a refusal", calls)
	}

	authority.collect = nil
	inspectRunning(t, d)
	if _, _, _, calls := cordon.snapshot(); calls == 0 {
		t.Fatal("the passed check started no recovery")
	}
	authority.collect = ErrAuthorityUnavailable
	inspectRunning(t, d)
}

// TestCheckRefusalEndsWhenItsCheckPasses: the pass of the off-lock check ends
// the refusal, so a locked reconstruction that then can't reach its authority,
// or fails with its caller's context, leaves none to answer.
func TestCheckRefusalEndsWhenItsCheckPasses(t *testing.T) {
	t.Parallel()
	d, authority, _, _ := newReplacedBuildDriver(t, &fakeCordon{}, phaseRunning, nil)
	keepCheckRefusal(t, d, authority)
	authority.collect = nil
	inspectRefused(t, d, errNotConformant, 1)
	authority.collect = ErrAuthorityUnavailable
	inspectRunning(t, d)

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	authority.collect = context.Canceled
	if _, err := d.Inspect(ended, testInvoke); !errors.Is(err, context.Canceled) {
		t.Fatalf("Inspect under an ended context = %v, want %v", err, context.Canceled)
	}
	authority.collect = ErrAuthorityUnavailable
	inspectRunning(t, d)
}

// TestRelaunchRefusalStandsUntilAllowed: a refused relaunch is answered while
// the collect check and the recovery that lead to the next one run, at the
// cadence they had before (#3894), until the relaunch is allowed.
func TestRelaunchRefusalStandsUntilAllowed(t *testing.T) {
	t.Parallel()
	refused := domain.ErrAdmissionConfigurationMismatch
	release := make(chan struct{})
	cordon := &fakeCordon{
		startedFn: func(string) (bool, error) { return false, nil },
		launchFn: func(context.Context, CordonLaunch) (CordonEnd, error) {
			<-release
			return CordonEnd{}, ErrCordonDetached
		},
	}
	d, authority, _, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	keepRelaunchRefusal(t, d)
	inspectRefused(t, d, refused, 6)
	if collects, starts := countAsked(authority, "collect"), countAsked(authority, "start"); collects != 6 || starts != 3 {
		t.Errorf("checks in 9 calls = %d collect, %d start; want 6 and 3", collects, starts)
	}

	// Neither check reaching its authority ends the refusal, whichever of
	// them it is.
	authority.start = ErrAuthorityUnavailable
	inspectRefused(t, d, refused, 4)
	authority.collect = ErrAuthorityUnavailable
	inspectRefused(t, d, refused, 4)
	authority.start, authority.collect = refused, nil
	inspectRefused(t, d, refused, 3)

	// The collect check's own refusal is answered while it stands, and the
	// relaunch's after it, with no running between them.
	authority.collect = errNotConformant
	for {
		_, err := d.Inspect(t.Context(), testInvoke)
		d.recoveries.Wait()
		if errors.Is(err, errNotConformant) {
			break
		}
		if !errors.Is(err, refused) {
			t.Fatalf("Inspect = %v, want %v until the collect check refuses", err, refused)
		}
	}
	authority.collect = nil
	for {
		_, err := d.Inspect(t.Context(), testInvoke)
		d.recoveries.Wait()
		if errors.Is(err, refused) {
			break
		}
		if !errors.Is(err, errNotConformant) {
			t.Fatalf("Inspect = %v, want %v until the collect check passes", err, errNotConformant)
		}
	}

	// A recovery that finds another running returns nil without asking
	// anything, so it says nothing about the relaunch.
	d.mu.Lock()
	d.recovering[testInvoke] = struct{}{}
	d.mu.Unlock()
	inspectRefused(t, d, refused, 4)
	d.mu.Lock()
	delete(d.recovering, testInvoke)
	d.mu.Unlock()
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 {
		t.Fatalf("launches = %d under a refusal, want none", len(launches))
	}

	authority.start = nil
	for range 4 {
		got, err := d.Inspect(t.Context(), testInvoke)
		d.recoveries.Wait()
		if err == nil {
			if got = inspectRunning(t, d); !got.Live {
				t.Fatalf("Inspect = %+v after the relaunch was allowed, want a live session", got)
			}
			d.mu.Lock()
			done := d.running[testInvoke].done
			d.mu.Unlock()
			close(release)
			<-done
			return
		}
	}
	t.Fatal("Inspect still answers the refusal after the relaunch was allowed")
}

// TestKeptRefusalEndsWithItsCause: whichever refusal is kept, read or not, it
// is never answered for an intent that ended, went live, moved on, or lost
// its host, so it can't hold an attempt whose cause is gone.
func TestKeptRefusalEndsWithItsCause(t *testing.T) {
	t.Parallel()
	const studio = domain.ExecutionHostID("mac-studio")
	kept := map[string]func(*testing.T, *Driver, *replacedBuildAuthority){
		"a check's refusal": keepCheckRefusal,
		"a relaunch's refusal": func(t *testing.T, d *Driver, _ *replacedBuildAuthority) {
			keepRelaunchRefusal(t, d)
		},
		"a relaunch's refusal not yet read": func(t *testing.T, d *Driver, _ *replacedBuildAuthority) {
			inspectRunning(t, d)
			inspectRunning(t, d)
		},
	}
	stopped := func(t *testing.T, d *Driver, _ *fakeCordon) {
		if err := d.CancelAndConfirm(t.Context(), testInvoke); err != nil {
			t.Fatalf("CancelAndConfirm: %v", err)
		}
	}
	moved := func(t *testing.T, d *Driver, _ *fakeCordon) {
		d.mu.Lock()
		defer d.mu.Unlock()
		in, err := d.loadIntentAdmission(t.Context(), testInvoke)
		if err != nil {
			t.Fatal(err)
		}
		in.Phase = phaseSeeding
		if err := d.saveIntent(in); err != nil {
			t.Fatal(err)
		}
	}
	// unloadable has the intent's record fail to authenticate for now, as a
	// released export's does when its journal can't be read.
	unloadable := func(end func(*testing.T, *Driver, *fakeCordon)) func(*testing.T, *Driver, *fakeCordon) {
		return func(t *testing.T, d *Driver, cordon *fakeCordon) {
			end(t, d, cordon)
			d.authority.(*replacedBuildAuthority).err = ErrRecoveryRetryable
		}
	}
	ends := map[string]struct {
		end  func(*testing.T, *Driver, *fakeCordon)
		want exec.Inspection
	}{
		"a Stop ended it": {stopped, exec.Inspection{Status: exec.StatusCanceled}},
		"a Stop ended it, and it can't be loaded": {
			unloadable(stopped), exec.Inspection{Status: exec.StatusRunning},
		},
		"a session is live": {func(_ *testing.T, d *Driver, _ *fakeCordon) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.running[testInvoke] = &session{cancel: func() {}}
			d.authority = stubAuthority{}
		}, exec.Inspection{Status: exec.StatusRunning, Live: true}},
		"a session holds an export it can't save": {func(t *testing.T, d *Driver, _ *fakeCordon) {
			if err := d.retainRecoveredIntent(intent{InvocationID: testInvoke}, errors.New("disk full")); err != nil {
				t.Fatal(err)
			}
		}, exec.Inspection{Status: exec.StatusRunning}},
		"the phase moved": {moved, exec.Inspection{Status: exec.StatusRunning}},
		"the phase moved, and it can't be loaded": {
			unloadable(moved), exec.Inspection{Status: exec.StatusRunning},
		},
		"its host was declared lost": {func(_ *testing.T, d *Driver, _ *fakeCordon) {
			d.hostLost = func(context.Context, domain.ExecutionHostID) (bool, error) { return true, nil }
		}, exec.Inspection{Status: exec.StatusRunning}},
	}
	for keptName, keep := range kept {
		for endName, test := range ends {
			t.Run(fmt.Sprintf("%s/%s", keptName, endName), func(t *testing.T) {
				t.Parallel()
				cordon := &fakeCordon{
					startedFn: func(string) (bool, error) { return false, nil },
					cancelErr: ErrCordonNoRun,
				}
				d, authority, _, _ := newReplacedBuildDriver(t, cordon, phaseRunning, func(s *exec.StartSpec) {
					s.RunnerClass, s.ExecutionHostID = domain.BackendCordonedHostProcess, studio
				})
				keep(t, d, authority)
				test.end(t, d, cordon)
				got, err := d.Inspect(t.Context(), testInvoke)
				d.recoveries.Wait()
				if err != nil || got != test.want {
					t.Fatalf("Inspect = %+v, %v; want %+v", got, err, test.want)
				}
				d.mu.Lock()
				defer d.mu.Unlock()
				_, check := d.checkRefusals[testInvoke]
				_, relaunch := d.relaunchRefusals[testInvoke]
				if check || relaunch {
					t.Errorf("kept a check's refusal %t, a relaunch's %t; want neither", check, relaunch)
				}
			})
		}
	}
}

// TestRelaunchRefusalEndsOnceTheRunStarted: a launch that claims its directory
// late leaves nothing to relaunch, so recovery waits for the run's end and
// Inspect answers running.
func TestRelaunchRefusalEndsOnceTheRunStarted(t *testing.T) {
	t.Parallel()
	started := false
	recovering, release := make(chan struct{}), make(chan struct{})
	cordon := &fakeCordon{
		startedFn: func(string) (bool, error) { return started, nil },
		recoverFn: func(CordonExportRequest) (CordonRecovery, error) {
			close(recovering)
			<-release
			return CordonRecovery{}, errors.New("the run's processes may still be alive")
		},
	}
	d, _, _, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	keepRelaunchRefusal(t, d)
	started = true
	inspectRefused(t, d, domain.ErrAdmissionConfigurationMismatch, 1)
	// This call starts the recovery, so it still answers the refusal.
	if _, err := d.Inspect(t.Context(), testInvoke); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
		t.Fatalf("Inspect = %v, want %v", err, domain.ErrAdmissionConfigurationMismatch)
	}
	<-recovering
	got, err := d.Inspect(t.Context(), testInvoke)
	close(release)
	d.recoveries.Wait()
	if err != nil || got.Status != exec.StatusRunning {
		t.Fatalf("Inspect while the run's end is awaited = %+v, %v; want running", got, err)
	}
}

// TestAllowedRelaunchEndsItsRefusal: an allowed relaunch whose launch is over
// before the next call leaves its intent running and not live, as the refusal
// did, and the refusal isn't answered for it.
func TestAllowedRelaunchEndsItsRefusal(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{
		startedFn: func(string) (bool, error) { return false, nil },
		launchFn: func(context.Context, CordonLaunch) (CordonEnd, error) {
			return CordonEnd{}, ErrCordonDetached
		},
	}
	d, authority, _, _ := newReplacedBuildDriver(t, cordon, phaseRunning, nil)
	keepRelaunchRefusal(t, d)
	authority.start = nil
	// The check, then the recovery that relaunches.
	inspectRefused(t, d, domain.ErrAdmissionConfigurationMismatch, 2)
	d.mu.Lock()
	sess := d.running[testInvoke]
	d.mu.Unlock()
	if sess != nil {
		<-sess.done
	}
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 1 {
		t.Fatalf("launches = %d, want the allowed relaunch", len(launches))
	}
	if in, err := d.loadIntentAdmission(t.Context(), testInvoke); err != nil || in.Phase != phaseRunning {
		t.Fatalf("intent = %+v, %v; want phase %s", in, err, phaseRunning)
	}
	inspectRunning(t, d)
}
