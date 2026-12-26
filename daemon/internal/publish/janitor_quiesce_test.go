package publish_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func drainIs(inForce bool) func() (bool, error) {
	return func() (bool, error) { return inForce, nil }
}

func TestJanitorQuiesceRevokesAndPausesPassesUntilTheDrainLifts(t *testing.T) {
	t.Parallel()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow()})
	j, _ := h.start(t)
	requireScheduledPass(t, h, j, "mint-701,mint-801")
	if err := j.Quiesce(t.Context()); err != nil || !j.QuiesceSettled() {
		t.Fatalf("quiesce = %v, settled %t", err, j.QuiesceSettled())
	}
	if got := h.forge.takeEffects(); got != "revoke-701,revoke-801" {
		t.Fatalf("quiesce effects = %s", got)
	}
	h.requireDeadlines(t)

	h.forge.advance(time.Minute - time.Nanosecond)
	if err := j.ResumeUnless(drainIs(true)); err != nil {
		t.Fatal(err)
	}
	if err := j.RunScheduledPass(t.Context()); !errors.Is(err, publish.ErrJanitorQuiesced) {
		t.Fatalf("pass under the drain = %v, want the quiesce refusal", err)
	}
	if !j.AllowsRepository(501, 701, fixtureRepositoryID) {
		t.Fatal("a refused pass withdrew coverage before its 60 seconds ended")
	}
	h.forge.advance(time.Nanosecond)
	if j.ActiveFor(501) || j.AllowsRepository(501, 701, fixtureRepositoryID) ||
		j.AwaitAllowsRepository(501, 701, fixtureRepositoryID) {
		t.Fatal("quiesced coverage outlived its 60 seconds")
	}

	if err := j.ResumeUnless(drainIs(false)); err != nil {
		t.Fatal(err)
	}
	requireScheduledPass(t, h, j, "mint-701,mint-801")
	h.forge.advance(2 * time.Minute)
	if !j.ActiveFor(501) {
		t.Fatal("a resumed pass's coverage still expires")
	}
}

func TestJanitorQuiesceKeepsATokenItCouldNotRevokeAndRetries(t *testing.T) {
	t.Parallel()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow(), revokeStatus: http.StatusBadGateway})
	j, _ := h.start(t)
	requireScheduledPass(t, h, j, "mint-701,mint-801")
	if err := j.Quiesce(t.Context()); err == nil || j.QuiesceSettled() {
		t.Fatalf("quiesce = %v, settled %t, want the failed revoke to hold it open", err, j.QuiesceSettled())
	}
	h.requireDeadlines(t, fixedNow().Add(69*time.Minute))
	h.forge.mu.Lock()
	h.forge.revokeStatus = 0
	h.forge.mu.Unlock()
	h.forge.takeEffects()
	if err := j.Quiesce(t.Context()); err != nil || !j.QuiesceSettled() {
		t.Fatalf("retry = %v, settled %t", err, j.QuiesceSettled())
	}
	if got := h.forge.takeEffects(); got != "revoke-701" {
		t.Fatalf("retry effects = %s, want only the unproven revoke", got)
	}
	h.requireDeadlines(t)
}

func TestJanitorQuiesceSettlesATokenPastItsDeadline(t *testing.T) {
	t.Parallel()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow(), revokeStatus: http.StatusBadGateway})
	j, _ := h.start(t)
	requireScheduledPass(t, h, j, "mint-701,mint-801")
	if err := j.Quiesce(t.Context()); err == nil {
		t.Fatal("quiesce proved a revoke GitHub failed")
	}
	h.forge.takeEffects()
	h.forge.advance(69 * time.Minute)
	if err := j.Quiesce(t.Context()); err != nil || !j.QuiesceSettled() {
		t.Fatalf("quiesce past the deadline = %v, settled %t", err, j.QuiesceSettled())
	}
	if got := h.forge.takeEffects(); got != "" {
		t.Fatalf("effects = %s, want no revoke of an expired token", got)
	}
	h.requireDeadlines(t)
}

func TestJanitorAbandonedAfterQuiesceLeavesNoNewStrike(t *testing.T) {
	t.Parallel()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow()})
	unrevoked := fixedNow().Add(30 * time.Minute)
	h.seed(t, unrevoked)
	abandoned, _ := h.start(t)
	requireScheduledPass(t, h, abandoned, "mint-701,mint-801")
	if err := abandoned.Quiesce(t.Context()); err != nil || !abandoned.QuiesceSettled() {
		t.Fatalf("quiesce = %v", err)
	}
	h.requireDeadlines(t, unrevoked)
	h.forge.takeEffects()
	assertMintsAfterRestart(t, h, unrevoked)
}

type stallingTransport struct {
	t       *testing.T
	forge   *heldTokenForge
	mu      sync.Mutex
	stalled bool
	onMint  func()
}

func (s *stallingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	stalled, onMint := s.stalled, s.onMint
	s.mu.Unlock()
	mint := strings.HasSuffix(r.URL.Path, "/access_tokens")
	if stalled && (mint || r.URL.Path == "/installation/token") {
		if mint && onMint != nil {
			onMint()
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	recorder := httptest.NewRecorder()
	s.forge.serve(s.t, recorder, r)
	return recorder.Result(), nil
}

func (s *stallingTransport) stall(onMint func()) {
	s.mu.Lock()
	s.stalled, s.onMint = true, onMint
	s.mu.Unlock()
}

func stallingJanitor(t *testing.T) (*publish.InstallationJanitor, *stallingTransport, *memoryMintStrikes) {
	t.Helper()
	transport := &stallingTransport{t: t, forge: &heldTokenForge{now: fixedNow()}}
	strikes := newMemoryMintStrikes()
	j, err := publish.NewInstallationJanitor(twoRegistrationKeystore(t), &http.Client{Transport: transport},
		"http://forge.invalid", twoRegistrationAuthority(), &removalRecorder{}, &captureMintRecorder{},
		strikes, transport.forge.clock, 4)
	if err != nil {
		t.Fatal(err)
	}
	return j, transport, strikes
}

func TestJanitorQuiesceWaitsForThePassInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		j, transport, strikes := stallingJanitor(t)
		transport.stall(nil)
		pass := make(chan error, 1)
		go func() { pass <- j.RunScheduledPass(t.Context()) }()
		synctest.Wait()
		quiesced := make(chan error, 1)
		go func() { quiesced <- j.Quiesce(t.Context()) }()
		synctest.Wait()
		if j.QuiesceSettled() {
			t.Fatal("settled while a pass was in flight")
		}
		if err := <-pass; !errors.Is(err, publish.ErrJanitorUnsafeForTest) {
			t.Fatalf("pass = %v, want the unknown mint outcome", err)
		}
		if err := <-quiesced; err != nil || !j.QuiesceSettled() {
			t.Fatalf("quiesce = %v, settled %t", err, j.QuiesceSettled())
		}
		if strikes.count(701) != 1 {
			t.Fatal("quiesce cleared the strike of a mint with an unknown outcome")
		}
	})
}

func TestJanitorCloseIsBoundedAndKeepsUnprovenStrikes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		closeAtMint bool
		strikes701  int
		limit       time.Duration
	}{
		"during the refresh revoke": {strikes701: 1, limit: 20 * time.Second},
		"during the mint":           {closeAtMint: true, strikes701: 2, limit: 40 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				j, transport, strikes := stallingJanitor(t)
				if err := j.RunScheduledPass(t.Context()); err != nil {
					t.Fatal(err)
				}
				transport.forge.advance(55 * time.Minute)
				reached := make(chan struct{}, 1)
				transport.stall(func() { reached <- struct{}{} })
				pass := make(chan error, 1)
				go func() { pass <- j.RunScheduledPass(t.Context()) }()
				if tc.closeAtMint {
					<-reached
				}
				synctest.Wait()

				started := time.Now()
				if err := j.Close(context.Background()); err == nil {
					t.Fatal("close reported revokes that never answered as proven")
				}
				if took := time.Since(started); took != tc.limit {
					t.Fatalf("close took %s, want %s, inside the 50s bound", took, tc.limit)
				}
				if err := <-pass; err == nil {
					t.Fatal("the interrupted pass reported success")
				}
				if strikes.count(701) != tc.strikes701 || strikes.count(801) != 1 {
					t.Fatalf("strikes = %d and %d, want %d and 1", strikes.count(701), strikes.count(801), tc.strikes701)
				}
				if err := j.RunScheduledPass(t.Context()); err == nil {
					t.Fatal("a closed janitor started a pass")
				}
			})
		})
	}
}
